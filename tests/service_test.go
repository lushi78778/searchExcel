package tests

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"

	"searchExcel/internal/config"
	"searchExcel/internal/handler"
	"searchExcel/internal/service"
	"searchExcel/internal/sse"
)

func archive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, data := range files {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func writeArchive(t *testing.T, root string, data []byte) string {
	t.Helper()
	path := filepath.Join(root, "input.zip")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func testSearcher(t *testing.T) *service.SearcherService {
	t.Helper()
	ss, err := service.OpenSearcher(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	return ss
}

func xlsFixture(t *testing.T, name string) []byte {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("testdata", "xls", name))
	if err != nil {
		t.Fatal(err)
	}
	packed, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(encoded)), ""))
	if err != nil {
		t.Fatal(err)
	}
	r, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRecursiveZIP(t *testing.T) {
	root := t.TempDir()
	inner := archive(t, map[string][]byte{"深层/名单.XLSX": []byte("fixture"), "说明.txt": []byte("ignored")})
	outer := archive(t, map[string][]byte{"资料/子包.ZIP": inner, "资料/旧表.xls": []byte("fixture"), "__MACOSX/._表.xlsx": []byte("ignored")})
	if err := service.ExtractExcel(writeArchive(t, root, outer), root, sse.NewBroker()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"资料/子包.ZIP.解压/深层/名单.XLSX", "资料/旧表.xls"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "资料/子包.ZIP")); !os.IsNotExist(err) {
		t.Fatal("nested ZIP should be removed after extraction")
	}
}

func TestInvalidArchives(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string][]byte
		want  string
	}{
		{"traversal", map[string][]byte{"../escape.xlsx": []byte("x")}, "不安全"},
		{"windows traversal", map[string][]byte{"..\\escape.xlsx": []byte("x")}, "不安全"},
		{"empty", map[string][]byte{"说明.txt": []byte("text")}, "没有 Excel"},
		{"corrupt nested", map[string][]byte{"坏包.zip": []byte("bad")}, "无法打开"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			err := service.ExtractExcel(writeArchive(t, root, archive(t, tc.files)), root, sse.NewBroker())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

func TestZIPDepthLimit(t *testing.T) {
	data := archive(t, map[string][]byte{"sheet.xlsx": []byte("x")})
	for i := 0; i < 10; i++ {
		data = archive(t, map[string][]byte{"nested.zip": data})
	}
	root := t.TempDir()
	if err := service.ExtractExcel(writeArchive(t, root, data), root, sse.NewBroker()); err == nil || !strings.Contains(err.Error(), "8 层") {
		t.Fatalf("unexpected %v", err)
	}
}

func TestIndexShortValuesDedupAndReplacement(t *testing.T) {
	ss := testSearcher(t)
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetSheetRow("Sheet1", "A1", &[]string{"姓名", "编号", "重复编号"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]string{"张三", "A+B", "A+B"})
	index := func() {
		tx, err := ss.GetDB().Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = ss.IndexExcelFile(tx, "fixture.xlsx", f); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	index()
	index()
	results, hits, err := ss.SearchByID(" 张三 \n张三\nA+B\n不存在")
	if err != nil {
		t.Fatal(err)
	}
	if hits != 2 || len(results["张三"]) != 1 || len(results["A+B"]) != 1 {
		t.Fatalf("unexpected hits: %d, %#v", hits, results)
	}
	var count int
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM cell_keys").Scan(&count)
	if count != 2 {
		t.Fatalf("duplicate records: %d", count)
	}
	_ = f.SetSheetRow("Sheet1", "A2", &[]string{"李四", "B", "B"})
	index()
	r, _, _ := ss.SearchByID("张三\n李四\nB")
	if len(r["张三"]) != 0 || len(r["B"]) != 1 {
		t.Fatal("reindex did not replace old values")
	}
}

func TestAllUnreadableRebuildPreservesIndex(t *testing.T) {
	ss := testSearcher(t)
	_, _ = ss.GetDB().Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('原数据','old','Sheet1','[]','[]')")
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "损坏.xlsx"), []byte("bad"), 0644)
	is := service.NewIndexerService(ss, sse.NewBroker())
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatalf("不可读文件应跳过：%v", err)
	}
	_, n, err := ss.SearchByID("原数据")
	if err != nil || n != 1 {
		t.Fatal("original index lost")
	}
}

func TestConversionWithoutOutputKeepsOriginal(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "旧表.xls")
	_ = os.WriteFile(original, []byte("original"), 0644)
	fs := service.NewFileService(nil, sse.NewBroker())
	if err := fs.ConvertDirectory(root); err != nil {
		t.Fatalf("解析失败应跳过：%v", err)
	}
	if data, err := os.ReadFile(original); err != nil || string(data) != "original" {
		t.Fatal("original lost")
	}
}

func TestFormattedCellValue(t *testing.T) {
	ss := testSearcher(t)
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetCellValue("Sheet1", "A1", "编号")
	_ = f.SetCellValue("Sheet1", "A2", 12)
	format := "00000"
	style, err := f.NewStyle(&excelize.Style{CustomNumFmt: &format})
	if err != nil {
		t.Fatal(err)
	}
	_ = f.SetCellStyle("Sheet1", "A2", "A2", style)
	tx, _ := ss.GetDB().Begin()
	if _, err = ss.IndexExcelFile(tx, "formatted.xlsx", f); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit()
	_, hits, err := ss.SearchByID("00012")
	if err != nil || hits != 1 {
		t.Fatalf("formatted identifier not searchable: %d %v", hits, err)
	}
}

func TestArchiveBudget(t *testing.T) {
	for _, b := range []*service.ArchiveBudget{{Bytes: service.MaxExpandedBytes}, {Entries: service.MaxZipEntries}} {
		root := t.TempDir()
		path := writeArchive(t, root, archive(t, map[string][]byte{"table.xlsx": []byte("x")}))
		if err := service.ExtractArchive(path, root, b, 0); err == nil {
			t.Fatal("archive budget bypassed")
		}
	}
}

func TestUnreadableFileIsPreservedForRetry(t *testing.T) {
	ss := testSearcher(t)
	root := t.TempDir()
	bad := filepath.Join(root, "导入-坏包")
	_ = os.MkdirAll(bad, 0755)
	_ = os.WriteFile(filepath.Join(bad, "broken.xlsx"), []byte("bad"), 0644)
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = root
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	broker := sse.NewBroker()
	is := service.NewIndexerService(ss, broker)
	fs := service.NewFileService(is, broker)
	fs.ProcessDirectory(bad, false)
	if _, err := os.Stat(filepath.Join(bad, "broken.xlsx")); err != nil {
		t.Fatal(err)
	}
	if job := broker.Snapshot(); job.Step != "finished" || job.Level != "warning" {
		t.Fatalf("解析失败应警告完成：%+v", job)
	}
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatalf("failed import blocked rebuild: %v", err)
	}
}

func TestMixedLegacyAndNormalizedSearch(t *testing.T) {
	ss := testSearcher(t)
	_, err := ss.GetDB().Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('张三','legacy.xlsx','Sheet1','[\"姓名\"]','[\"张三\"]')")
	if err != nil {
		t.Fatal(err)
	}
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetSheetRow("Sheet1", "A1", &[]string{"姓名"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]string{"张三"})
	tx, _ := ss.GetDB().Begin()
	if _, err = ss.IndexExcelFile(tx, "new.xlsx", f); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit()
	_, hits, err := ss.SearchByID("张三")
	if err != nil || hits != 2 {
		t.Fatalf("compatibility: %d %v", hits, err)
	}
	tx, _ = ss.GetDB().Begin()
	if _, err = ss.IndexExcelFile(tx, "legacy.xlsx", f); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit()
	_, hits, err = ss.SearchByID("张三")
	if err != nil || hits != 2 {
		t.Fatalf("replacement: %d %v", hits, err)
	}
	var old int
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM records").Scan(&old)
	if old != 0 {
		t.Fatal("legacy file not replaced")
	}
}

func TestConcurrentPipelineMatchesSerial(t *testing.T) {
	root := t.TempDir()
	f := benchmarkWorkbook(t, 200, 5)
	for i := 0; i < 8; i++ {
		out, _ := os.Create(filepath.Join(root, fmt.Sprintf("file-%d.xlsx", i)))
		_ = f.Write(out)
		_ = out.Close()
	}
	ss := testSearcher(t)
	t.Setenv("INDEX_WORKERS", "4")
	is := service.NewIndexerService(ss, sse.NewBroker())
	if err := is.IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	var rows, keys int
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM excel_rows").Scan(&rows)
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM cell_keys").Scan(&keys)
	if rows != 1600 || keys != 8000 {
		t.Fatalf("missing data: rows=%d keys=%d", rows, keys)
	}
	t.Setenv("INDEX_WORKERS", "1")
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	_, hits, err := ss.SearchByID("value-000001-01")
	if err != nil || hits != 8 {
		t.Fatalf("serial mismatch: %d %v", hits, err)
	}
}

func TestCanceledPipelineRollsBack(t *testing.T) {
	ss := testSearcher(t)
	_, _ = ss.GetDB().Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('keep','old','Sheet1','[]','[]')")
	root := t.TempDir()
	f := benchmarkWorkbook(t, 10, 5)
	out, _ := os.Create(filepath.Join(root, "valid.xlsx"))
	_ = f.Write(out)
	_ = out.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	is := service.NewIndexerService(ss, sse.NewBroker())
	is.SetContext(ctx)
	if err := is.IndexDirectory(root, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	_, hits, err := ss.SearchByID("keep")
	if err != nil || hits != 1 {
		t.Fatal("old index not preserved")
	}
	var n int
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM excel_rows").Scan(&n)
	if n != 0 {
		t.Fatal("partial transaction committed")
	}
}

func TestClearIndexShrinksAndWipesDatabaseFile(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data.db")
	ss, err := service.OpenSearcher(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	f := excelize.NewFile()
	_ = f.SetSheetRow("Sheet1", "A1", &[]string{"姓名", "备注"})
	secret := "待彻底擦除的敏感特征编号_99887766"
	padding := strings.Repeat("填充文本数据用于扩大数据库页占用_", 40)
	for row := 2; row <= 600; row++ {
		axis, _ := excelize.CoordinatesToCellName(1, row)
		_ = f.SetSheetRow("Sheet1", axis, &[]string{secret, padding})
	}
	tx, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ss.IndexExcelFile(tx, "sample.xlsx", f); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	beforeStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if beforeStat.Size() < 200<<10 {
		t.Fatalf("写入后 data.db 体积异常偏小：%d", beforeStat.Size())
	}

	if err := ss.ClearIndex(); err != nil {
		t.Fatalf("ClearIndex 失败：%v", err)
	}

	afterStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterStat.Size() >= beforeStat.Size()/2 || afterStat.Size() > 128<<10 {
		t.Fatalf("清空后 data.db 未收缩：before=%d after=%d", beforeStat.Size(), afterStat.Size())
	}
	rawBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawBytes, []byte(secret)) {
		t.Fatal("清空后 data.db 文件中仍残留旧数据字节")
	}
}

func TestBuiltinXLSConvertAndSearch(t *testing.T) {
	t.Setenv("CONVERT_WORKERS", "3")
	root := t.TempDir()
	data := xlsFixture(t, "cached.b64")
	paths := []string{"名单.xls", "子目录/名单.XLS", "子目录/再次/名单.xls"}
	for _, name := range paths {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	ss := testSearcher(t)
	broker := sse.NewBroker()
	is := service.NewIndexerService(ss, broker)
	fs := service.NewFileService(is, broker)
	if err := fs.ConvertDirectory(root); err != nil {
		t.Fatal(err)
	}
	if err := is.IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"张三", "000123", "001234", "987654321098765432", "2025-01-02 03:04:05", strings.Repeat("长文本汉字", 2000)} {
		result, hits, err := ss.SearchByID(query)
		if err != nil || hits != uint64(len(paths)) {
			t.Fatalf("检索结果不完整：长度 %d，命中 %d，错误 %v", len(query), hits, err)
		}
		for _, hit := range result[query] {
			if !strings.HasPrefix(hit.FilePath, canonicalRoot+string(os.PathSeparator)) || filepath.Ext(hit.FilePath) != ".xlsx" {
				t.Fatalf("来源路径错误：%s", hit.FilePath)
			}
		}
	}
	for _, name := range paths {
		path := filepath.Join(root, filepath.FromSlash(name))
		after, err := os.ReadFile(path)
		if err != nil || sha256.Sum256(after) != sha256.Sum256(data) {
			t.Fatal("原 XLS 被修改")
		}
		if service.ConvertedFile(path) == "" {
			t.Fatal("成功转换未生成标记")
		}
	}
	if err := fs.ConvertDirectory(root); err != nil {
		t.Fatal(err)
	}
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	if _, n, err := ss.SearchByID("000123"); err != nil || n != uint64(len(paths)) {
		t.Fatalf("重复整理异常：%d %v", n, err)
	}
}

func TestBuiltinXLSDoesNotOverwrite(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "名单.xls")
	_ = os.WriteFile(source, xlsFixture(t, "cached.b64"), 0644)
	existing := filepath.Join(root, "名单.xlsx")
	_ = os.WriteFile(existing, []byte("已有文件"), 0644)
	fs := service.NewFileService(nil, sse.NewBroker())
	if err := fs.ConvertDirectory(root); err != nil {
		t.Fatal(err)
	}
	if got := service.ConvertedFile(source); got != source+".xlsx" {
		t.Fatalf("文件名冲突处理错误：%s", got)
	}
	if data, _ := os.ReadFile(existing); string(data) != "已有文件" {
		t.Fatal("覆盖已有 XLSX")
	}
}

func TestBuiltinXLSFailureAndCancellation(t *testing.T) {
	encrypted := []byte{
		0x09, 0x08, 0x04, 0x00, 0x00, 0x06, 0x05, 0x00,
		0x2f, 0x00, 0x02, 0x00, 0x00, 0x00,
		0x0a, 0x00, 0x00, 0x00,
	}
	for name, data := range map[string][]byte{
		"加密": encrypted,
		"损坏": []byte("broken"),
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "失败.xls")
			_ = os.WriteFile(source, data, 0644)
			ss := testSearcher(t)
			_, _ = ss.GetDB().Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('原索引','old','Sheet1','[]','[]')")
			broker := sse.NewBroker()
			fs := service.NewFileService(service.NewIndexerService(ss, broker), broker)
			fs.ProcessDirectory(root, true)
			if _, n, err := ss.SearchByID("原索引"); err != nil || n != 1 {
				t.Fatal("失败重建丢失旧索引")
			}
			if service.ConvertedFile(source) != "" {
				t.Fatal("失败文件被标记为成功")
			}
			matches, _ := filepath.Glob(filepath.Join(root, "*.xlsx"))
			if len(matches) != 0 {
				t.Fatal("失败遗留 XLSX")
			}
			if after, _ := os.ReadFile(source); !bytes.Equal(after, data) {
				t.Fatal("失败后源文件改变")
			}
		})
	}
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "名单.xls"), xlsFixture(t, "cached.b64"), 0644)
	fs := service.NewFileService(nil, sse.NewBroker())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fs.SetContext(ctx)
	if err := fs.ConvertDirectory(root); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消未返回错误：%v", err)
	}
}

func TestWebRouterAndEmbeddedAssets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	filesDir := t.TempDir()
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = filesDir
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })

	ss := testSearcher(t)
	broker := sse.NewBroker()
	is := service.NewIndexerService(ss, broker)
	fs := service.NewFileService(is, broker)

	engine := gin.New()
	handler.RegisterRoutes(engine, fs, ss, broker)

	for _, path := range []string{"/", "/static/js/main.js", "/static/css/style.css", "/api/system/status"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s 返回状态码 %d", path, rec.Code)
		}
		if rec.Body.Len() == 0 {
			t.Fatalf("GET %s 响应为空", path)
		}
	}
}

func TestConfiguredUploadDirectoryDownload(t *testing.T) {
	for _, linked := range []bool{false, true} {
		name := "普通目录"
		if linked {
			name = "符号链接目录"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if linked {
				if err := os.Mkdir(filepath.Join(root, "storage"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("storage", filepath.Join(root, "files")); err != nil {
					t.Skipf("系统不允许创建符号链接：%v", err)
				}
			}
			old := *config.Conf
			t.Cleanup(func() { *config.Conf = old })
			t.Chdir(root)
			if err := os.WriteFile("config.yaml", []byte("paths:\n  files_path: ./files\ndatabase:\n  path: ./data.db\n"), 0644); err != nil {
				t.Fatal(err)
			}
			config.Init("config.yaml")
			book := excelize.NewFile()
			defer book.Close()
			_ = book.SetCellStr("Sheet1", "A1", "编号")
			_ = book.SetCellStr("Sheet1", "A2", "LINK-123")
			source := filepath.Join(config.Conf.Paths.FilesPath, "sample.xlsx")
			out, err := os.Create(source)
			if err != nil {
				t.Fatal(err)
			}
			if err = book.Write(out); err != nil {
				out.Close()
				t.Fatal(err)
			}
			if err = out.Close(); err != nil {
				t.Fatal(err)
			}
			ss := testSearcher(t)
			broker := sse.NewBroker()
			indexer := service.NewIndexerService(ss, broker)
			if err = indexer.IndexDirectory(config.Conf.Paths.FilesPath, false); err != nil {
				t.Fatal(err)
			}
			results, hits, err := ss.SearchByID("LINK-123")
			if err != nil || hits != 1 {
				t.Fatalf("搜索失败：%d %v", hits, err)
			}
			path := results["LINK-123"][0].FilePath
			engine := gin.New()
			handler.RegisterRoutes(engine, service.NewFileService(indexer, broker), ss, broker)
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download?"+url.Values{"path": {path}}.Encode(), nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("上传目录链接时下载失败：%d %s", rec.Code, rec.Body.String())
			}
			if !filepath.IsAbs(path) {
				t.Fatalf("索引未保存完整路径：%s", path)
			}
		})
	}
}
