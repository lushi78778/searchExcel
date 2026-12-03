package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	upload := func() int {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, err := form.CreateFormFile("file", "合成样本.zip")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(zipData); err != nil {
			t.Fatal(err)
		}
		if err = form.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/upload/zip", &body)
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
	if code := upload(); code != http.StatusAccepted {
		t.Fatalf("首次上传：%d", code)
	}
	if code := upload(); code != http.StatusConflict {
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
	if _, hits, err := ss.SearchByID("SYNTHETIC-ID"); err != nil || hits != 1 {
		t.Fatalf("一次上传的搜索结果：%d %v", hits, err)
	}
}
