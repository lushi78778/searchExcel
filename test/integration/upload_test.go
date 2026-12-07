package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/handler"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

// 只使用临时合成表格，验证真实上传接口、后台整理及并发提交互斥。
func TestUploadCreatesOneBatchAndRejectsConcurrentSubmission(t *testing.T) {
	root := t.TempDir()
	old := *config.Conf
	t.Cleanup(func() { *config.Conf = old })
	config.Conf.Paths.FilesPath = filepath.Join(root, "files")
	ss := testSearcher(t)
	broker := sse.NewBroker()
	updates := make(chan string, 128)
	broker.AddClient(updates)
	defer broker.RemoveClient(updates)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	indexer := service.NewIndexerService(ss, broker)
	indexer.SetContext(ctx)
	fs := service.NewFileService(indexer, broker)
	engine := gin.New()
	handler.RegisterRoutes(engine, fs, ss, broker)

	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetSheetRow("Sheet1", "A1", &[]string{"编号"}); err != nil {
		t.Fatal(err)
	}
	if err := f.SetSheetRow("Sheet1", "A2", &[]string{"SYNTHETIC-ID"}); err != nil {
		t.Fatal(err)
	}
	xlsx, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	zipData := archive(t, map[string][]byte{"目录/样本.xlsx": xlsx.Bytes()})
	upload := func(payload []byte) int {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, err := form.CreateFormFile("file", "合成样本.zip")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err = form.Close(); err != nil {
			t.Fatal(err)
		}
		req := newLocalRequest(http.MethodPost, "/api/upload/zip", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec.Code
	}

	// 占用数据库连接，让后台任务确定处于处理中，无需依靠任务耗时碰运气。
	hold, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if code := upload(zipData); code != http.StatusAccepted {
		t.Fatalf("首次上传：%d", code)
	}
	if code := upload(zipData); code != http.StatusConflict {
		t.Fatalf("重复提交未被阻止：%d", code)
	}
	if err = hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case raw := <-updates:
			var update sse.ProgressUpdate
			if err = json.Unmarshal([]byte(raw), &update); err != nil {
				t.Fatal(err)
			}
			if update.Step == "error" {
				t.Fatal(update.Message)
			}
			if update.Step != "finished" {
				continue
			}
		case <-deadline.C:
			t.Fatal("后台上传任务未完成")
		}
		break
	}
	entries, err := os.ReadDir(config.Conf.Paths.FilesPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("一次上传产生 %d 个批次", len(entries))
	}
	batch := entries[0].Name()
	if !strings.HasPrefix(batch, "导入-合成样本-") {
		t.Fatalf("上传后批次尚未发布：%q", batch)
	}
	file := filepath.Join(config.Conf.Paths.FilesPath, batch, "目录", "样本.xlsx")
	if data, err := os.ReadFile(file); err != nil || !bytes.Equal(data, xlsx.Bytes()) {
		t.Fatalf("发布后的工作簿内容不一致：%v", err)
	}
	if _, err := os.Stat(filepath.Join(config.Conf.Paths.FilesPath, batch, ".upload.zip")); !os.IsNotExist(err) {
		t.Fatalf("上传临时压缩包仍在正式目录：%v", err)
	}
	if _, hits, err := ss.SearchByID("SYNTHETIC-ID"); err != nil || hits != 1 {
		t.Fatalf("一次上传的搜索结果：%d %v", hits, err)
	}
	// 模拟进程在批次发布前退出，已有库和重新整理都应忽略遗留的暂存批次。
	staged := filepath.Join(config.Conf.Paths.FilesPath, ".导入-未完成-123")
	if err := os.Mkdir(staged, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "样本.xlsx"), xlsx.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if batches, err := ss.ListBatches(); err != nil || len(batches) != 1 || batches[0].Name != batch {
		t.Fatalf("未完成批次被列出：%v %v", batches, err)
	}
	if err := indexer.IndexDirectory(config.Conf.Paths.FilesPath, true); err != nil {
		t.Fatal(err)
	}
	if _, hits, err := ss.SearchByID("SYNTHETIC-ID"); err != nil || hits != 1 {
		t.Fatalf("重新整理纳入了未完成的批次：%d %v", hits, err)
	}
	var broken bytes.Buffer
	archive := zip.NewWriter(&broken)
	entry, err := archive.CreateHeader(&zip.FileHeader{Name: "损坏.xlsx", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	const marker = "payload-for-crc-check"
	if _, err := entry.Write([]byte(marker)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	pos := bytes.Index(broken.Bytes(), []byte(marker))
	if pos < 0 {
		t.Fatal("缺少 CRC 测试内容")
	}
	broken.Bytes()[pos] ^= 1
	if code := upload(broken.Bytes()); code != http.StatusBadRequest {
		t.Fatalf("ZIP 校验失败的 HTTP 状态：%d", code)
	}
	if after, err := os.ReadDir(config.Conf.Paths.FilesPath); err != nil || len(after) != 2 {
		t.Fatalf("失败批次未清理：%v %v", after, err)
	}
}
