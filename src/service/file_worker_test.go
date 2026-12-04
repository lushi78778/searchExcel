package service

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/sse"
)

func TestFileWorkerHelper(t *testing.T) {
	flag := slices.Index(os.Args, FileWorkerFlag)
	if flag < 0 {
		return
	}
	args := os.Args[flag+1:]
	operation, path := args[0], args[1]
	if !strings.HasPrefix(filepath.Base(path), "stop-"+operation) {
		if err := RunFileWorker(args, os.Stdin, os.Stdout); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	encoder := json.NewEncoder(os.Stdout)
	if err := encoder.Encode(workerFrame{Ready: true}); err != nil {
		t.Fatal(err)
	}
	switch operation {
	case "extract":
		if err := os.WriteFile(path, []byte("partial extraction"), 0600); err != nil {
			t.Fatal(err)
		}
	case "convert":
		if err := os.WriteFile(args[2], []byte("partial conversion"), 0600); err != nil {
			t.Fatal(err)
		}
	case "index":
		err := readIndexFile(context.Background(), path, args[2], func(batch indexBatch) error {
			return encoder.Encode(workerFrame{Sheet: batch.sheet, Header: batch.header, Rows: batch.rows})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {}
}

func TestImportContinuesAfterFileWorkersAreTerminated(t *testing.T) {
	t.Setenv("EXTRACT_WORKERS", "1")
	t.Setenv("CONVERT_WORKERS", "1")
	t.Setenv("INDEX_WORKERS", "1")
	root := t.TempDir()
	files := filepath.Join(root, "资料 (合成样本)")
	if err := os.Mkdir(files, 0755); err != nil {
		t.Fatal(err)
	}
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = files
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	ss, err := OpenSearcher(filepath.Join(root, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	broker := sse.NewBroker()
	updates := make(chan string, 100)
	broker.AddClient(updates)
	defer broker.RemoveClient(updates)
	indexer := NewIndexerService(ss, broker)
	fs := NewFileService(indexer, broker)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker := fileWorker{executable: executable, prefix: []string{"-test.run=^TestFileWorkerHelper$", "--"}}
	fs.worker, indexer.worker = worker, worker
	archive := filepath.Join(root, "fixtures.zip")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zipper := zip.NewWriter(file)
	write := func(name string, data []byte) {
		t.Helper()
		entry, err := zipper.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	xls := []byte("<html><table><tr><td>编号</td></tr><tr><td>GOOD-XLS</td></tr></table></html>")
	write("stop-extract.xlsx", []byte("discard this synthetic entry"))
	write("stop-convert.xls", xls)
	write("stop-index.xlsx", workerWorkbook(t, "PARTIAL-XLSX"))
	write("正常.xls", xls)
	write("正常.xlsx", workerWorkbook(t, "GOOD-XLSX"))
	if err := errors.Join(zipper.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	broker.TryStart("导入合成资料")
	paths, skipped, err := extractExcelPaths(archive, files, &ArchiveBudget{broker: broker, ctx: context.Background(), worker: worker})
	if err != nil || skipped != 1 || len(paths) != 4 {
		t.Fatalf("解压后路径数=%d 跳过=%d 错误=%v", len(paths), skipped, err)
	}
	fs.processDirectory(files, false, paths, skipped)
	for key, count := range map[string]uint64{"GOOD-XLS": 1, "GOOD-XLSX": 1, "PARTIAL-XLSX": 0} {
		if _, got, err := ss.SearchByID(key); err != nil || got != count {
			t.Fatalf("%s 命中 %d，预期 %d：%v", key, got, count, err)
		}
	}
	for _, name := range []string{"stop-extract.xlsx", "stop-convert.xlsx"} {
		if _, err := os.Stat(filepath.Join(files, name)); !os.IsNotExist(err) {
			t.Fatalf("半成品 %s 被发布：%v", name, err)
		}
	}
	if job := broker.Snapshot(); job.Step != "finished" || job.Level != "warning" || !strings.Contains(job.Message, "跳过 3 个") {
		t.Fatalf("导入未带警告完成：%+v", job)
	}
	var messages []string
	for len(updates) > 0 {
		var update sse.ProgressUpdate
		if err := json.Unmarshal([]byte(<-updates), &update); err != nil {
			t.Fatal(err)
		}
		if update.Level == "warning" {
			messages = append(messages, update.Message)
		}
	}
	log := strings.Join(messages, "\n")
	for _, name := range []string{"stop-extract.xlsx", "stop-convert.xls", "stop-index.xlsx"} {
		if !strings.Contains(log, "已跳过「"+name+"」") || !strings.Contains(log, "子进程中断") {
			t.Fatalf("缺少中断记录 %s：%s", name, log)
		}
	}
}

func TestUnavailableWorkerIsATaskError(t *testing.T) {
	worker := fileWorker{executable: filepath.Join(t.TempDir(), "missing-worker.exe")}
	_, err := worker.run(context.Background(), "index", "workbook.xlsx", nil, nil, nil)
	var setup *workerSetupError
	if !errors.As(err, &setup) || skipFileError(err) {
		t.Fatalf("子进程无法启动时应报告任务错误：%v", err)
	}
}

func workerWorkbook(t *testing.T, keyword string) []byte {
	t.Helper()
	book := excelize.NewFile()
	defer book.Close()
	if err := errors.Join(book.SetCellStr("Sheet1", "A1", "编号"), book.SetCellStr("Sheet1", "A2", keyword)); err != nil {
		t.Fatal(err)
	}
	data, err := book.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
