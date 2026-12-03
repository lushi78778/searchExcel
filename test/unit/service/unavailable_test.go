package service_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

func syntheticXLSX(t *testing.T, path, id string) {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	if err := f.SetCellStr("Sheet1", "A1", "编号"); err != nil {
		t.Fatal(err)
	}
	if err := f.SetCellStr("Sheet1", "A2", id); err != nil {
		t.Fatal(err)
	}
	if err := f.SaveAs(path); err != nil {
		t.Fatal(err)
	}
}

func TestMissingFilesDoNotStopRemainingImport(t *testing.T) {
	t.Setenv("CONVERT_WORKERS", "1")
	t.Setenv("INDEX_WORKERS", "1")
	root := t.TempDir()
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = root
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	xls := filepath.Join(root, "01-正常.xls")
	if err := os.WriteFile(xls, xlsFixture(t, "cached.b64"), 0644); err != nil {
		t.Fatal(err)
	}
	xlsx := filepath.Join(root, "01-正常.xlsx")
	syntheticXLSX(t, xlsx, "HEALTHY-XLSX")
	missingXLS := filepath.Join(root, "00-已删除.xls")
	missingXLSX := filepath.Join(root, "00-已删除.xlsx")
	ss := testSearcher(t)
	broker := sse.NewBroker()
	updates := make(chan string, 100)
	broker.AddClient(updates)
	defer broker.RemoveClient(updates)
	if !broker.TryStart("开始") {
		t.Fatal("无法开始")
	}
	fs := service.NewFileService(service.NewIndexerService(ss, broker), broker)
	// 清单保留已被外部删除的来源，确保跳过可以计数、解释，而不是静默遗漏。
	fs.ProcessDirectory(root, false, missingXLS, missingXLSX, xls, xlsx)
	job := broker.Snapshot()
	if job.Running || job.Step != "finished" || job.Level != "warning" || !strings.Contains(job.Message, "成功 2 个文件") || !strings.Contains(job.Message, "跳过 2 个") {
		t.Fatalf("任务未正常完成：%+v", job)
	}
	for _, id := range []string{"HEALTHY-XLSX", "张三"} {
		if _, hits, err := ss.SearchByID(id); err != nil || hits != 1 {
			t.Fatalf("正常文件未保留：%s %d %v", id, hits, err)
		}
	}
	warnings := map[string]bool{}
	for len(updates) > 0 {
		var update sse.ProgressUpdate
		if err := json.Unmarshal([]byte(<-updates), &update); err != nil {
			t.Fatal(err)
		}
		if update.Level == "warning" && strings.Contains(update.Message, "已不存在") {
			warnings[update.Message] = true
		}
	}
	if len(warnings) != 2 {
		t.Fatalf("没有解释每个跳过来源：%v", warnings)
	}
	if _, err := os.Stat(filepath.Join(root, ".failed")); !os.IsNotExist(err) {
		t.Fatal("正常批次被隔离")
	}
	if !broker.TryStart("下次任务") {
		t.Fatal("跳过文件后任务锁未释放")
	}
}

func TestFileDeletedAfterScanDoesNotBlockIndexing(t *testing.T) {
	t.Setenv("INDEX_WORKERS", "1")
	root := t.TempDir()
	missing := filepath.Join(root, "00-处理中删除.xlsx")
	syntheticXLSX(t, missing, "REMOVED")
	syntheticXLSX(t, filepath.Join(root, "01-正常.xlsx"), "KEPT")
	ss := testSearcher(t)
	broker := sse.NewBroker()
	broker.TryStart("开始")
	indexer := service.NewIndexerService(ss, broker)
	hold, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	before := ss.GetDB().Stats().WaitCount
	done := make(chan error, 1)
	go func() { done <- indexer.IndexDirectory(root, false) }()
	deadline := time.Now().Add(5 * time.Second)
	for ss.GetDB().Stats().WaitCount == before {
		if time.Now().After(deadline) {
			t.Fatal("未到达目录扫描后的写入阶段")
		}
		time.Sleep(time.Millisecond)
	}
	if err = os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	if err = hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("文件删除后索引卡住")
	}
	if _, hits, err := ss.SearchByID("KEPT"); err != nil || hits != 1 {
		t.Fatalf("正常来源未完成：%d %v", hits, err)
	}
	if _, hits, err := ss.SearchByID("REMOVED"); err != nil || hits != 0 {
		t.Fatalf("被删除来源仍有部分索引：%d %v", hits, err)
	}
	job := broker.Snapshot()
	if job.Running || job.Step != "finished" || !strings.Contains(job.Message, "跳过 1 个") {
		t.Fatalf("任务状态错误：%+v", job)
	}
}

func TestAllUnavailableFilesFinishWithWarning(t *testing.T) {
	root := t.TempDir()
	ss := testSearcher(t)
	broker := sse.NewBroker()
	broker.TryStart("开始")
	service.NewFileService(service.NewIndexerService(ss, broker), broker).ProcessDirectory(root, false, filepath.Join(root, "已删除.xls"))
	job := broker.Snapshot()
	if job.Running || job.Step != "finished" || job.Level != "warning" || !strings.Contains(job.Message, "成功 0 个文件") {
		t.Fatalf("全部跳过后卡住：%+v", job)
	}
}
