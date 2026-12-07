package service_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

func TestIncrementalRebuildReusesUnchangedFilesAndUpdatesOnlyChanges(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "files")
	if err := os.Mkdir(directory, 0755); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	write := func(name, value string, mtime time.Time) {
		t.Helper()
		path := filepath.Join(directory, name+".xls")
		data := "<table><tr><td>编号</td></tr><tr><td>" + value + "</td></tr></table>"
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	write("keep", "KEEP", oldTime)
	write("empty", "", oldTime)
	write("mtime", "OLD-MTIME", oldTime)
	write("size", "OLD-SIZE", oldTime)
	write("remove", "REMOVE", oldTime)
	dbPath := filepath.Join(root, "index.db")
	open := func() *service.SearcherService {
		t.Helper()
		ss, err := service.OpenSearcher(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ss.Close() })
		return ss
	}
	ss := open()
	if err := service.NewIndexerService(ss, sse.NewBroker()).IndexDirectory(directory, false); err != nil {
		t.Fatal(err)
	}
	if err := ss.Close(); err != nil {
		t.Fatal(err)
	}
	ss = open()
	// 触发器阻止删除 KEEP，用于验证新增和变更文件的事务会复用未变更文件的索引。
	if _, err := ss.GetDB().Exec(`CREATE TRIGGER retain_unchanged BEFORE DELETE ON cell_keys WHEN old.value='KEEP' BEGIN SELECT RAISE(ABORT,'unchanged key deleted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(directory, "remove.xls")); err != nil {
		t.Fatal(err)
	}
	write("mtime", "NEW-MTIME", oldTime.Add(time.Hour))
	write("size", "NEW-SIZE-LONGER", oldTime)
	write("add", "ADDED", oldTime)
	broker := sse.NewBroker()
	indexer := service.NewIndexerService(ss, broker)
	if err := indexer.IndexDirectory(directory, true); err != nil {
		t.Fatal(err)
	}
	if state := broker.Snapshot(); !strings.Contains(state.Message, "复用 2 个") {
		t.Fatalf("the unchanged workbook and header-only workbook were not reused: %+v", state)
	}
	for query, expected := range map[string]uint64{
		"KEEP": 1, "ADDED": 1, "NEW-MTIME": 1, "NEW-SIZE-LONGER": 1,
		"OLD-MTIME": 0, "OLD-SIZE": 0, "REMOVE": 0,
	} {
		if _, hits, err := ss.SearchByID(query); err != nil || hits != expected {
			t.Fatalf("%s: hits=%d want=%d, err=%v", query, hits, expected, err)
		}
	}
	if err := indexer.IndexDirectory(directory, true); err != nil {
		t.Fatal(err)
	}
	if state := broker.Snapshot(); !strings.Contains(state.Message, "复用 5 个") {
		t.Fatalf("unchanged second run did not reuse every workbook: %+v", state)
	}
}

func TestForcedRebuildRereadsReplacementWithUnchangedMetadata(t *testing.T) {
	root := t.TempDir()
	previous := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = root
	t.Cleanup(func() { config.Conf.Paths.FilesPath = previous })
	path := filepath.Join(root, "工作簿.xls")
	stamp := time.Now().Add(-time.Hour).Truncate(time.Second)
	write := func(key string) {
		t.Helper()
		data := "<table><tr><td>编号</td></tr><tr><td>" + key + "</td></tr></table>"
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	ss := testSearcher(t)
	broker := sse.NewBroker()
	indexer := service.NewIndexerService(ss, broker)
	write("OLD")
	if err := indexer.IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	write("NEW")
	if err := indexer.IndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	if _, hits, err := ss.SearchByID("OLD"); err != nil || hits != 1 {
		t.Fatalf("同大小同时间的替换未保持增量复用行为：%d %v", hits, err)
	}
	updates := make(chan string, 30)
	broker.AddClient(updates)
	defer broker.RemoveClient(updates)
	<-updates // 丢弃订阅时发送的上次任务快照。
	if err := service.NewFileService(indexer, broker).RebuildAll(); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	var job sse.ProgressUpdate
	for job.Step != "finished" {
		select {
		case raw := <-updates:
			if err := json.Unmarshal([]byte(raw), &job); err != nil || job.Step == "error" {
				t.Fatalf("强制重读失败：%+v %v", job, err)
			}
		case <-deadline.C:
			t.Fatal("强制重读超时")
		}
	}
	for key, want := range map[string]uint64{"OLD": 0, "NEW": 1} {
		if _, hits, err := ss.SearchByID(key); err != nil || hits != want {
			t.Fatalf("强制重读后 %s 命中 %d，预期 %d：%v", key, hits, want, err)
		}
	}
}

func TestIncrementalRebuildRefreshesDatabaseWithoutFileMetadata(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "legacy.xlsx")
	syntheticXLSX(t, path, "CURRENT")
	ss := testSearcher(t)
	if _, err := ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('LEGACY',?,'S','[]','[]')`, path); err != nil {
		t.Fatal(err)
	}
	broker := sse.NewBroker()
	indexer := service.NewIndexerService(ss, broker)
	if err := indexer.IndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	if _, hits, err := ss.SearchByID("CURRENT"); err != nil || hits != 1 {
		t.Fatalf("rebuild did not read the existing source: hits=%d, err=%v", hits, err)
	}
	if _, hits, err := ss.SearchByID("LEGACY"); err != nil || hits != 0 {
		t.Fatalf("rebuild left a legacy record: hits=%d, err=%v", hits, err)
	}
	if err := indexer.IndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	if state := broker.Snapshot(); !strings.Contains(state.Message, "复用 1 个") {
		t.Fatalf("legacy file did not get reusable metadata: %+v", state)
	}
}
