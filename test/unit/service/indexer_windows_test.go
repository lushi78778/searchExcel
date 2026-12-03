package service_test

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

func TestWindowsLockedExcelDoesNotStopOtherFiles(t *testing.T) {
	t.Setenv("INDEX_WORKERS", "1")
	root := t.TempDir()
	locked := filepath.Join(root, "00-占用.xlsx")
	syntheticXLSX(t, locked, "LOCKED")
	syntheticXLSX(t, filepath.Join(root, "01-正常.xlsx"), "KEPT")
	path, err := syscall.UTF16PtrFromString(locked)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := syscall.CreateFile(path, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(handle)
	ss := testSearcher(t)
	broker := sse.NewBroker()
	broker.TryStart("开始")
	if err := service.NewIndexerService(ss, broker).IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	if _, hits, err := ss.SearchByID("KEPT"); err != nil || hits != 1 {
		t.Fatalf("正常文件未处理：%d %v", hits, err)
	}
	if job := broker.Snapshot(); job.Running || job.Step != "finished" || !strings.Contains(job.Message, "跳过 1 个") {
		t.Fatalf("占用文件导致任务中断：%+v", job)
	}
}
