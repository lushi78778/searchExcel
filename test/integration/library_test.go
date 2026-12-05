package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/handler"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

const sampleKeyword = "LIBRARY-123"

func indexSampleLibrary(t *testing.T, ss *service.SearcherService) string {
	t.Helper()
	root := config.Conf.Paths.FilesPath
	book := excelize.NewFile()
	defer book.Close()
	if err := book.SetCellStr("Sheet1", "A1", "编号"); err != nil {
		t.Fatal(err)
	}
	if err := book.SetCellStr("Sheet1", "A2", sampleKeyword); err != nil {
		t.Fatal(err)
	}
	// 写入文件句柄，兼容 Windows 上较长的测试临时路径。
	source := filepath.Join(root, "sample.xlsx")
	out, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	writeErr, closeErr := book.Write(out), out.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("写入样本失败：%v %v", writeErr, closeErr)
	}
	if err := service.NewIndexerService(ss, sse.NewBroker()).IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	return source
}

func libraryRouter(ss *service.SearcherService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	broker := sse.NewBroker()
	indexer := service.NewIndexerService(ss, broker)
	engine := gin.New()
	handler.RegisterRoutes(engine, service.NewFileService(indexer, broker), ss, broker)
	return engine
}

func expectLibraryResponse(t *testing.T, engine http.Handler, method, path string, status int) {
	t.Helper()
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	if rec.Code != status {
		t.Fatalf("%s %s 返回 %d，预期 %d：%s", method, path, rec.Code, status, rec.Body)
	}
}

func expectLibraryHits(t *testing.T, ss *service.SearcherService, count uint64) []service.SearchResult {
	t.Helper()
	result, hits, err := ss.SearchByID(sampleKeyword)
	if err != nil || hits != count {
		t.Fatalf("资料命中 %d，预期 %d：%v", hits, count, err)
	}
	return result[sampleKeyword]
}

func TestClearLibraryRestoresFilesWhenIndexDeletionFails(t *testing.T) {
	old := config.Conf.Paths.FilesPath
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	config.Conf.Paths.FilesPath = t.TempDir()
	ss := testSearcher(t)
	source := indexSampleLibrary(t, ss)
	download := "/api/download?" + url.Values{"path": {source}}.Encode()
	engine := libraryRouter(ss)
	if _, err := ss.GetDB().Exec(`CREATE TRIGGER test_clear_failure BEFORE DELETE ON cell_keys BEGIN SELECT RAISE(ABORT, 'synthetic database failure'); END;`); err != nil {
		t.Fatal(err)
	}
	expectLibraryResponse(t, engine, http.MethodPost, "/api/system/clear", http.StatusInternalServerError)
	expectLibraryHits(t, ss, 1)
	expectLibraryResponse(t, engine, http.MethodGet, download, http.StatusOK)
	if _, err := ss.GetDB().Exec("DROP TRIGGER test_clear_failure"); err != nil {
		t.Fatal(err)
	}
	expectLibraryResponse(t, engine, http.MethodPost, "/api/system/clear", http.StatusOK)
	expectLibraryHits(t, ss, 0)
	expectLibraryResponse(t, engine, http.MethodGet, download, http.StatusNotFound)
}

func TestRecoverPendingClearUsesDatabaseCommit(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		committed bool
	}{
		{name: "提交前中止"},
		{name: "提交后中止", committed: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			old := config.Conf.Paths.FilesPath
			t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
			root := t.TempDir()
			config.Conf.Paths.FilesPath = root
			ss := testSearcher(t)
			source := indexSampleLibrary(t, ss)
			stage := filepath.Join(root, service.ClearStagingDirectory)
			if err := os.Mkdir(stage, 0700); err != nil {
				t.Fatal(err)
			}
			staged := filepath.Join(stage, filepath.Base(source))
			if err := os.Rename(source, staged); err != nil {
				t.Fatal(err)
			}
			engine := libraryRouter(ss)
			expectLibraryResponse(t, engine, http.MethodGet, "/api/download?"+url.Values{"path": {staged}}.Encode(), http.StatusNotFound)
			if scenario.committed {
				if _, err := ss.GetDB().Exec(`BEGIN; DELETE FROM cell_keys; DELETE FROM excel_rows; DELETE FROM excel_sheets; INSERT INTO pending_clear VALUES (1); COMMIT;`); err != nil {
					t.Fatal(err)
				}
			}
			if err := ss.RecoverPendingClear(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(stage); !os.IsNotExist(err) {
				t.Fatalf("暂存目录未完成恢复：%v", err)
			}
			expectedHits, expectedStatus := uint64(1), http.StatusOK
			if scenario.committed {
				expectedHits, expectedStatus = 0, http.StatusNotFound
			}
			expectLibraryHits(t, ss, expectedHits)
			expectLibraryResponse(t, engine, http.MethodGet, "/api/download?"+url.Values{"path": {source}}.Encode(), expectedStatus)
		})
	}
}

func TestLibraryDownloadAfterRelocation(t *testing.T) {
	old := config.Conf.Paths.FilesPath
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	root := t.TempDir()
	from := filepath.Join(root, "files")
	if err := os.Mkdir(from, 0755); err != nil {
		t.Fatal(err)
	}
	config.Conf.Paths.FilesPath = from
	database := filepath.Join(root, "index.db")
	ss, err := service.OpenSearcher(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	source := indexSampleLibrary(t, ss)
	if err := ss.Close(); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "新目录")
	if err := os.Rename(from, destination); err != nil {
		t.Fatal(err)
	}
	config.Conf.Paths.FilesPath = destination
	ss, err = service.OpenSearcher(database)
	if err != nil {
		t.Fatal(err)
	}
	path := expectLibraryHits(t, ss, 1)[0].FilePath
	if filepath.Base(path) != filepath.Base(source) || filepath.Base(filepath.Dir(path)) != filepath.Base(destination) {
		t.Fatalf("结果使用了旧目录：%s", path)
	}
	expectLibraryResponse(t, libraryRouter(ss), http.MethodGet, "/api/download?"+url.Values{"path": {path}}.Encode(), http.StatusOK)
}

func TestClearAllDataConcurrentWithStatusPollingAndWriteProbes(t *testing.T) {
	old := config.Conf.Paths.FilesPath
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	root := t.TempDir()
	config.Conf.Paths.FilesPath = root
	ss := testSearcher(t)
	_ = indexSampleLibrary(t, ss)
	if err := os.WriteFile(filepath.Join(root, service.WriteProbePrefix+"stale"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	engine := libraryRouter(ss)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	for range 2 {
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					rec := httptest.NewRecorder()
					engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/system/status", nil))
					if rec.Code != http.StatusOK {
						t.Errorf("并发状态查询失败：%d %s", rec.Code, rec.Body.String())
						return
					}
				}
			}
		}()
	}
	expectLibraryResponse(t, engine, http.MethodPost, "/api/system/clear", http.StatusOK)
	close(stop)
	wg.Wait()
	expectLibraryHits(t, ss, 0)
}

func TestListAndDeleteSingleImportBatch(t *testing.T) {
	old := config.Conf.Paths.FilesPath
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	root := t.TempDir()
	config.Conf.Paths.FilesPath = root

	writeBatch := func(batchName, keyword string) {
		t.Helper()
		dir := filepath.Join(root, batchName)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		f := excelize.NewFile()
		defer f.Close()
		_ = f.SetCellStr("Sheet1", "A1", "编号")
		_ = f.SetCellStr("Sheet1", "A2", keyword)
		out, err := os.Create(filepath.Join(dir, "sample.xlsx"))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Write(out); err != nil {
			out.Close()
			t.Fatal(err)
		}
		_ = out.Close()
	}
	writeBatch("导入-甲批次-1001", "BATCH-ALPHA")
	writeBatch("导入-乙批次-1002", "BATCH-BETA")

	ss := testSearcher(t)
	if err := service.NewIndexerService(ss, sse.NewBroker()).IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	engine := libraryRouter(ss)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/system/batches", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("获取批次列表失败：%d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Batches []service.BatchSummary `json:"batches"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Batches) != 2 {
		t.Fatalf("预期 2 个批次，实际 %d：%+v", len(listResp.Batches), listResp.Batches)
	}
	for _, b := range listResp.Batches {
		if b.Files != 1 || b.Rows != 1 {
			t.Fatalf("批次统计异常：%+v", b)
		}
	}

	// 非法路径名必须被拒绝。
	for _, bad := range []string{"../outside", ".failed", "a/b"} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/system/batches/delete", strings.NewReader(`{"name":"`+bad+`"}`))
		req.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("非法批次名 %q 未拒绝：%d", bad, rec.Code)
		}
	}

	// 删除单个批次后，仅该批次文件和索引被删除，另一批次完好保留。
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/system/batches/delete", strings.NewReader(`{"name":"导入-甲批次-1001"}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("删除单批次失败：%d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "导入-甲批次-1001")); !os.IsNotExist(err) {
		t.Fatalf("甲批次目录未删除：%v", err)
	}
	if _, hits, err := ss.SearchByID("BATCH-ALPHA"); err != nil || hits != 0 {
		t.Fatalf("甲批次索引未清理：hits=%d err=%v", hits, err)
	}
	if _, hits, err := ss.SearchByID("BATCH-BETA"); err != nil || hits != 1 {
		t.Fatalf("乙批次索引被误删：hits=%d err=%v", hits, err)
	}
}

func TestBatchDeleteRecovery(t *testing.T) {
	for _, scenario := range []string{"未提交", "已提交", "同名冲突", "写入提交标记失败"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			old := config.Conf.Paths.FilesPath
			config.Conf.Paths.FilesPath = root
			t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
			const batchName = "导入-恢复测试"
			batch := filepath.Join(root, batchName)
			if err := os.Mkdir(batch, 0755); err != nil {
				t.Fatal(err)
			}
			const filename = "sample.xls"
			source := filepath.Join(batch, filename)
			if err := os.WriteFile(source, []byte("<table><tr><td>编号</td></tr><tr><td>"+sampleKeyword+"</td></tr></table>"), 0600); err != nil {
				t.Fatal(err)
			}
			ss := testSearcher(t)
			if err := service.NewIndexerService(ss, sse.NewBroker()).IndexDirectory(root, false); err != nil {
				t.Fatal(err)
			}
			stage := filepath.Join(root, service.BatchDeleteStagingDirectory)
			if scenario == "写入提交标记失败" {
				if _, err := ss.GetDB().Exec(`CREATE TRIGGER reject_batch_commit BEFORE INSERT ON pending_batch_delete BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
					t.Fatal(err)
				}
				if err := ss.DeleteBatch(batchName); err == nil {
					t.Fatal("预期删除失败并回滚")
				}
			} else {
				if err := os.Mkdir(stage, 0700); err != nil {
					t.Fatal(err)
				}
				stagedBatch := filepath.Join(stage, batchName)
				if err := os.Rename(batch, stagedBatch); err != nil {
					t.Fatal(err)
				}
				stagedSource := filepath.Join(stagedBatch, filename)
				expectLibraryResponse(t, libraryRouter(ss), http.MethodGet, "/api/download?"+url.Values{"path": {stagedSource}}.Encode(), http.StatusNotFound)
				if scenario == "同名冲突" {
					if err := os.Mkdir(batch, 0755); err != nil {
						t.Fatal(err)
					}
					if err := ss.RecoverPendingBatchDelete(); err == nil {
						t.Fatal("预期恢复报告同名冲突")
					}
					if _, err := os.Stat(stagedSource); err != nil {
						t.Fatalf("恢复失败后原件未保留：%v", err)
					}
					return
				}
				if scenario == "已提交" {
					if _, err := ss.GetDB().Exec(`BEGIN; DELETE FROM cell_keys; DELETE FROM excel_rows; DELETE FROM excel_sheets; DELETE FROM excel_indexed_files; INSERT INTO pending_batch_delete VALUES (1); COMMIT;`); err != nil {
						t.Fatal(err)
					}
				}
				if err := ss.RecoverPendingBatchDelete(); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat(stage); !os.IsNotExist(err) {
				t.Fatalf("暂存目录仍存在：%v", err)
			}
			if scenario == "已提交" {
				expectLibraryHits(t, ss, 0)
				if _, err := os.Stat(source); !os.IsNotExist(err) {
					t.Fatalf("已提交的批次被错误恢复：%v", err)
				}
				return
			}
			expectLibraryHits(t, ss, 1)
			if _, err := os.Stat(source); err != nil {
				t.Fatalf("原件未恢复：%v", err)
			}
		})
	}
}

func TestBatchStatisticsMixMetadataAndLegacyRows(t *testing.T) {
	root := t.TempDir()
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = root
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	for _, name := range []string{"modern", "legacy"} {
		path := filepath.Join(root, name, "sample.xls")
		if err := os.Mkdir(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ss := testSearcher(t)
	if _, err := ss.GetDB().Exec(`
 INSERT INTO excel_indexed_files(file_path,size,mtime_ns,row_count) VALUES('files:/modern/sample.xls',0,0,5);
 INSERT INTO excel_sheets(id,file_path,sheet_name,header_json) VALUES
   (1,'files:/modern/sample.xls','Sheet1','[]'), (2,'files:/legacy/sample.xls','Sheet1','[]');
 INSERT INTO excel_sheets(id,file_path,sheet_name,header_json) VALUES(3,?,'旧路径别名','[]');
 INSERT INTO excel_rows(sheet_id,row_number,data_json) VALUES(1,2,'[]'),(2,2,'[]'),(2,3,'[]'),(3,2,'[]');`, filepath.Join(root, "modern", "sample.xls")); err != nil {
		t.Fatal(err)
	}
	batches, err := ss.ListBatches()
	if err != nil || len(batches) != 2 {
		t.Fatalf("批次统计失败：%+v，%v", batches, err)
	}
	wantRows := map[string]int{"modern": 5, "legacy": 2}
	for _, batch := range batches {
		if batch.Files != 1 || batch.Rows != wantRows[batch.Name] {
			t.Fatalf("批次统计异常：%+v", batch)
		}
	}
	if _, err := ss.GetDB().Exec("DROP TABLE excel_rows"); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.ListBatches(); err == nil {
		t.Fatal("旧数据统计失败时不应返回部分结果")
	}
}
