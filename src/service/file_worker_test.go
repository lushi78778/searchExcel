package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/sse"
)

func TestFileWorkerHelper(t *testing.T) {
	flag := slices.Index(os.Args, FileWorkerFlag)
	if flag < 0 {
		return
	}
	err := serveFileWorker(os.Stdin, os.Stdout, func(req workerRequest, encoder *json.Encoder) workerFrame {
		if req.Operation == "extract" && strings.HasPrefix(filepath.Base(req.Output), ".导入-stop-extract-") {
			if err := os.WriteFile(filepath.Join(req.Output, "partial.xlsx"), []byte("incomplete"), 0600); err != nil {
				t.Fatal(err)
			}
			os.Exit(24)
		}
		if trace := os.Getenv("SEARCH_EXCEL_TEST_WORKER_TRACE"); trace != "" {
			file, err := os.OpenFile(trace, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = fmt.Fprintf(file, "%s %d\n", req.Operation, os.Getpid())
			if err := errors.Join(err, file.Close()); err != nil {
				t.Fatal(err)
			}
		}
		if filepath.Base(req.Source) == "block-index.xlsx" {
			if err := encoder.Encode(workerFrame{Rows: []indexRow{{Number: 2}}}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
		}
		brokenReply := filepath.Base(req.Source) == "broken-reply.xlsx"
		if !brokenReply && !strings.HasPrefix(filepath.Base(req.Source), "stop-"+req.Operation) {
			return handleWorkerRequest(req, encoder)
		}
		switch req.Operation {
		case "convert":
			if err := os.WriteFile(req.Output, []byte("partial conversion"), 0600); err != nil {
				t.Fatal(err)
			}
		case "index":
			err := readIndexFile(context.Background(), req.Source, req.Output, func(batch indexBatch) error {
				return encoder.Encode(workerFrame{Sheet: batch.sheet, Header: batch.header, Rows: batch.rows})
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if brokenReply {
			fmt.Fprintln(os.Stderr, "worker diagnostic before invalid reply")
			fmt.Fprintln(os.Stdout, "{]")
			os.Exit(23)
		}
		process, err := os.FindProcess(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		if err := process.Kill(); err != nil {
			t.Fatal(err)
		}
		select {}
	})
	if err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func TestXLSAndXLSXUseSameWorker(t *testing.T) {
	t.Setenv("INDEX_WORKERS", "1")
	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("SEARCH_EXCEL_TEST_WORKER_TRACE", trace)
	root := t.TempDir()
	path := filepath.Join(root, "sample.xls")
	if err := os.WriteFile(path, []byte("<table><tr><td>编号</td></tr><tr><td>SHARED-POOL</td></tr></table>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "another.xlsx"), workerWorkbook(t, "XLSX-POOL"), 0600); err != nil {
		t.Fatal(err)
	}
	ss, err := OpenSearcher(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	broker := sse.NewBroker()
	fs := NewFileService(NewIndexerService(ss, broker), broker)
	fs.worker = testFileWorker(t)
	fs.ProcessDirectory(root, true)
	if _, count, err := ss.SearchByID("SHARED-POOL"); err != nil || count != 1 {
		t.Fatalf("hits=%d err=%v state=%+v", count, err, broker.Snapshot())
	}
	data, err := os.ReadFile(trace)
	fields := strings.Fields(string(data))
	if err != nil || len(fields) != 4 || fields[0] != "index" || fields[2] != "index" || fields[1] != fields[3] {
		t.Fatalf("XLS and XLSX indexing must use the same PID: trace=%q err=%v", data, err)
	}
}

func TestCancelRequestInSharedPool(t *testing.T) {
	worker, stop := testFileWorker(t).reuse(context.Background(), 2)
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := worker.run(ctx, workerRequest{Operation: "index", Source: "block-index.xlsx"}, func(workerFrame) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || len(worker.idle) != 0 {
		t.Fatalf("canceled worker was retained or returned unexpected error: %v", err)
	}
	path := filepath.Join(t.TempDir(), "ok.xlsx")
	if err := os.WriteFile(path, workerWorkbook(t, "OK"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = worker.run(context.Background(), workerRequest{Operation: "index", Source: path}, func(workerFrame) error { return nil })
	if err != nil {
		t.Fatalf("replacement worker failed: %v", err)
	}
}

func testFileWorker(t *testing.T) fileWorker {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return fileWorker{executable: executable, prefix: []string{"-test.run=^TestFileWorkerHelper$", "--"}}
}

func TestImportContinuesAfterFileWorkersAreTerminated(t *testing.T) {
	t.Setenv("EXTRACT_WORKERS", "1")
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
	stderr, err := os.Create(filepath.Join(root, "worker.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	worker := testFileWorker(t)
	worker.stderr = stderr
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
	write("stop-index.xls", []byte("<table><tr><td>编号</td></tr><tr><td>PARTIAL-XLS</td></tr></table>"))
	write("stop-index.xlsx", workerWorkbook(t, "PARTIAL-XLSX"))
	write("broken-reply.xlsx", workerWorkbook(t, "PARTIAL-REPLY"))
	legacyName, err := simplifiedchinese.GB18030.NewEncoder().String("旧压缩格式/正常.xls")
	if err != nil {
		t.Fatal(err)
	}
	write(legacyName, xls)
	write("正常.xlsx", workerWorkbook(t, "GOOD-XLSX"))
	if err := errors.Join(zipper.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	broker.TryStart("导入合成资料")
	paths, skipped, err := fs.extractUpload(archive, files)
	if err != nil || skipped != 0 || len(paths) != 5 {
		t.Fatalf("解压后路径数=%d 跳过=%d 错误=%v", len(paths), skipped, err)
	}
	fs.processDirectory(files, false, paths, skipped)
	for key, count := range map[string]uint64{"GOOD-XLS": 1, "GOOD-XLSX": 1, "PARTIAL-XLSX": 0, "PARTIAL-XLS": 0, "PARTIAL-REPLY": 0} {
		if _, got, err := ss.SearchByID(key); err != nil || got != count {
			t.Fatalf("%s 命中 %d，预期 %d：%v", key, got, count, err)
		}
	}
	if _, err := os.Stat(filepath.Join(files, "stop-index.xls.xlsx")); !os.IsNotExist(err) {
		t.Fatalf("半成品被发布：%v", err)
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
	for _, name := range []string{"stop-index.xls", "stop-index.xlsx", "broken-reply.xlsx"} {
		if !strings.Contains(log, "已跳过「"+name+"」") || !strings.Contains(log, "子进程中断") {
			t.Fatalf("缺少中断记录 %s：%s", name, log)
		}
	}
	if !strings.Contains(log, "exit status 23") {
		t.Fatalf("缺少子进程实际退出码：%s", log)
	}
	data, err := os.ReadFile(stderr.Name())
	if err != nil || !strings.Contains(string(data), "worker diagnostic before invalid reply") {
		t.Fatalf("缺少子进程错误输出：%q (%v)", data, err)
	}
	path := fmt.Sprintf("%q", filepath.Join(files, "旧压缩格式", "正常.xls"))
	last := -1
	for _, phase := range []string{"开始解压条目", "开始写入解压条目", "解压条目结束"} {
		pos := strings.Index(string(data), phase+"：文件="+path)
		if pos <= last {
			t.Fatalf("缺少按顺序记录的解压阶段 %s：%s", phase, data)
		}
		last = pos
	}
}

func TestUploadSurvivesArchiveWorkerExit(t *testing.T) {
	root := t.TempDir()
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = root
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	broker := sse.NewBroker()
	fs := NewFileService(nil, broker)
	fs.worker = testFileWorker(t)
	var formBody bytes.Buffer
	writer := multipart.NewWriter(&formBody)
	part, err := writer.CreateFormFile("file", "stop-extract.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("ZIP worker failure fixture")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(&formBody, writer.Boundary()).ReadForm(1024)
	if err != nil {
		t.Fatal(err)
	}
	defer form.RemoveAll()
	err = fs.SaveAndUnzip(form.File["file"][0])
	var interrupted *workerInterrupted
	if !errors.As(err, &interrupted) || !strings.Contains(err.Error(), "exit status 24") {
		t.Fatalf("expected an archive worker interruption: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed batch was retained: %v %v", entries, err)
	}
	if snapshot := broker.Snapshot(); snapshot.Step != "error" || !broker.TryStart("下一批") {
		t.Fatalf("interrupted archive left the server busy: %+v", snapshot)
	}
}

func TestUnavailableWorkerIsATaskError(t *testing.T) {
	worker := fileWorker{executable: filepath.Join(t.TempDir(), "missing-worker.exe")}
	_, err := worker.run(context.Background(), workerRequest{Operation: "index", Source: "workbook.xlsx"}, nil)
	var setup *workerSetupError
	if !errors.As(err, &setup) || skipFileError(err) {
		t.Fatalf("子进程无法启动时应报告任务错误：%v", err)
	}
}

func TestWorkerReusesProcessAndRestartsAfterIdleExit(t *testing.T) {
	worker, stop := testFileWorker(t).reuse(context.Background(), 2)
	defer stop()
	dir := t.TempDir()
	ctx := context.Background()
	path := filepath.Join(dir, "sample.xlsx")
	if err := os.WriteFile(path, workerWorkbook(t, "REUSE"), 0600); err != nil {
		t.Fatal(err)
	}
	req := workerRequest{Operation: "index", Source: path}
	var rows int
	emit := func(frame workerFrame) error {
		rows += len(frame.Rows)
		return nil
	}
	if _, err := worker.run(ctx, req, emit); err != nil {
		t.Fatal(err)
	}
	process := <-worker.idle
	worker.idle <- process
	if _, err := worker.run(ctx, workerRequest{Operation: "index", Source: filepath.Join(dir, "missing.xlsx")}, emit); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing source error: %v", err)
	}
	if _, err := worker.run(ctx, req, emit); err != nil {
		t.Fatal(err)
	}
	retained := <-worker.idle
	worker.idle <- retained
	if retained != process || retained.jobs != 3 || rows != 2 {
		t.Fatal("normal and rejected requests must reuse the same worker")
	}
	if err := process.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var frame workerFrame
	if err := process.output.Decode(&frame); err != io.EOF {
		t.Fatalf("expected idle worker to close its pipe: %v", err)
	}
	if _, err := worker.run(ctx, req, emit); err != nil || rows != 3 {
		t.Fatalf("retry after idle worker exit: rows=%d err=%v", rows, err)
	}
	replacement := <-worker.idle
	worker.idle <- replacement
	if replacement == process {
		t.Fatal("dead worker was retained")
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
