package integration

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/handler"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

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

	for _, path := range []string{"/", "/static/js/compat.js", "/static/js/main.js", "/static/css/style.css", "/api/system/status"} {
		req := newLocalRequest(http.MethodGet, path, nil)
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
			engine.ServeHTTP(rec, newLocalRequest(http.MethodGet, "/api/download?"+url.Values{"path": {path}}.Encode(), nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("上传目录链接时下载失败：%d %s", rec.Code, rec.Body.String())
			}
			if !filepath.IsAbs(path) {
				t.Fatalf("索引未保存完整路径：%s", path)
			}
		})
	}
}

func TestLocalRequestGuardBlocksCrossSiteAndDNSRebinding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	filesDir := t.TempDir()
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = filesDir
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })

	ss := testSearcher(t)
	broker := sse.NewBroker()
	engine := gin.New()
	handler.RegisterRoutes(engine, service.NewFileService(service.NewIndexerService(ss, broker), broker), ss, broker)

	for _, tc := range []struct {
		name         string
		method, path string
		host         string
		origin       string
		referer      string
		fetchSite    string
		contentType  string
		xReqWith     string
		want         int
	}{
		{"同源本机请求允许", http.MethodPost, "/api/system/clear", "127.0.0.1:8080", "http://127.0.0.1:8080", "", "same-origin", "", "searchExcel", http.StatusOK},
		{"localhost同源允许", http.MethodGet, "/api/system/status", "localhost:8080", "", "", "same-origin", "", "", http.StatusOK},
		{"DNS重绑定Host拒绝", http.MethodGet, "/api/system/status", "evil.rebind.test:8080", "", "", "", "", "", http.StatusForbidden},
		{"跨域Origin拒绝清空", http.MethodPost, "/api/system/clear", "127.0.0.1:8080", "https://evil.example", "", "", "", "", http.StatusForbidden},
		{"null Origin拒绝清空", http.MethodPost, "/api/system/clear", "127.0.0.1:8080", "null", "", "", "", "", http.StatusForbidden},
		{"跨域Referer拒绝清空", http.MethodPost, "/api/system/clear", "127.0.0.1:8080", "", "http://evil.example/attack.html", "", "", "", http.StatusForbidden},
		{"无Origin旧浏览器表单拒绝清空", http.MethodPost, "/api/system/clear", "127.0.0.1:8080", "", "", "", "application/x-www-form-urlencoded", "", http.StatusForbidden},
		{"空Content-Type缺少自定义头拒绝清空", http.MethodPost, "/api/system/clear", "127.0.0.1:8080", "", "", "", "", "", http.StatusForbidden},
		{"缺少自定义头拒绝上传", http.MethodPost, "/api/upload/zip", "127.0.0.1:8080", "", "", "", "multipart/form-data", "", http.StatusForbidden},
		{"缺少自定义头拒绝搜索", http.MethodPost, "/api/search", "127.0.0.1:8080", "", "", "", "application/json", "", http.StatusForbidden},
		{"Sec-Fetch-Site跨站拒绝", http.MethodPost, "/api/system/rebuild", "127.0.0.1:8080", "", "", "cross-site", "", "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Host = tc.host
			req.RemoteAddr = "127.0.0.1:54321"
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.referer != "" {
				req.Header.Set("Referer", tc.referer)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			if tc.xReqWith != "" {
				req.Header.Set("X-Requested-With", tc.xReqWith)
			}
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s: got %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	t.Run("默认测试请求同样经过本机 Host 校验", func(t *testing.T) {
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/system/status", nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("未拒绝默认测试 Host：%d", rec.Code)
		}
	})
	t.Run("响应包含浏览器安全头", func(t *testing.T) {
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, newLocalRequest(http.MethodGet, "/api/system/status", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("状态接口异常：%d", rec.Code)
		}
		for header, want := range map[string]string{
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "no-referrer",
			"Content-Security-Policy": "default-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'",
		} {
			if got := rec.Header().Get(header); got != want {
				t.Fatalf("安全头 %s = %q，期望 %q", header, got, want)
			}
		}
	})
	t.Run("超大JSON请求体被拒绝", func(t *testing.T) {
		huge := `{"query":"` + strings.Repeat("a", 300<<10) + `"}`
		req := newLocalRequest(http.MethodPost, "/api/search", strings.NewReader(huge))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("超大 JSON 请求体应被拒绝：got %d", rec.Code)
		}
	})
	t.Run("隐藏目录文件禁止下载", func(t *testing.T) {
		failedDir := filepath.Join(config.Conf.Paths.FilesPath, ".failed", "bad-batch")
		if err := os.MkdirAll(failedDir, 0755); err != nil {
			t.Fatal(err)
		}
		secretFile := filepath.Join(failedDir, "secret.xlsx")
		if err := os.WriteFile(secretFile, []byte("secret"), 0644); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, newLocalRequest(http.MethodGet, "/api/download?path="+url.QueryEscape(secretFile), nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("隐藏目录文件应禁止下载：got %d", rec.Code)
		}
	})
}

func TestSearchKeywordLimitIgnoresBlankAndTrailingLines(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ss := testSearcher(t)
	broker := sse.NewBroker()
	engine := gin.New()
	handler.RegisterRoutes(engine, service.NewFileService(service.NewIndexerService(ss, broker), broker), ss, broker)

	var lines []string
	for i := 1; i <= 100; i++ {
		lines = append(lines, "KEY-"+strconv.Itoa(i))
	}
	body100 := `{"query":"` + strings.Join(lines, `\n`) + `\n\n"}`
	req := newLocalRequest(http.MethodPost, "/api/search", strings.NewReader(body100))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("100 个关键词带末尾空行应允许：%d %s", rec.Code, rec.Body.String())
	}

	lines = append(lines, "KEY-101")
	body101 := `{"query":"` + strings.Join(lines, `\n`) + `"}`
	req = newLocalRequest(http.MethodPost, "/api/search", strings.NewReader(body101))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("101 个关键词应拒绝：%d %s", rec.Code, rec.Body.String())
	}
}

func TestSearchExportXLSXReportsColumnLimit(t *testing.T) {
	ss := testSearcher(t)
	row := "[" + strings.Repeat(`"",`, excelize.MaxColumns-1) + `"WIDE"]`
	if _, err := ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('WIDE','宽表.xlsx','表一','[]',?)`, row); err != nil {
		t.Fatal(err)
	}
	broker := sse.NewBroker()
	engine := gin.New()
	handler.RegisterRoutes(engine, service.NewFileService(nil, broker), ss, broker)
	req := newLocalRequest(http.MethodPost, "/api/search/export", strings.NewReader(`{"query":"WIDE"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "CSV") {
		t.Fatalf("导出超宽工作表时应提示 CSV：%d %s", rec.Code, rec.Body.String())
	}
}

func TestSearchExportXLSXExpandsColumnsAndPreservesRowNumbers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = root
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })

	writeBook := func(name string, rows [][]string) {
		t.Helper()
		f := excelize.NewFile()
		defer f.Close()
		for i, row := range rows {
			axis, _ := excelize.CoordinatesToCellName(1, i+1)
			if err := f.SetSheetRow("Sheet1", axis, &row); err != nil {
				t.Fatal(err)
			}
		}
		out, err := os.Create(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Write(out); err != nil {
			out.Close()
			t.Fatal(err)
		}
		_ = out.Close()
	}
	writeBook("表1.xlsx", [][]string{
		{"姓名", "部门", "备注", "备注", "备注 (2)", "", "第 6 列"},
		{"张三", "销售部", "主表", "A1", "原表后缀", "无名列", "原表占位名"},
	})
	writeBook("表2.xlsx", [][]string{
		{"姓名", "电话"},
		{"张三", "13800001111"},
	})

	ss := testSearcher(t)
	broker := sse.NewBroker()
	indexer := service.NewIndexerService(ss, broker)
	if err := indexer.IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	engine := gin.New()
	handler.RegisterRoutes(engine, service.NewFileService(indexer, broker), ss, broker)

	req := newLocalRequest(http.MethodPost, "/api/search/export", strings.NewReader(`{"query":"张三"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("导出 XLSX 失败：%d %s", rec.Code, rec.Body.String())
	}
	exported, err := excelize.OpenReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("导出的不是有效 XLSX：%v", err)
	}
	defer exported.Close()
	rows, err := exported.GetRows("搜索结果")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("预期 1 行表头 + 2 行数据，实际 %d 行：%v", len(rows), rows)
	}
	columns := make(map[string]int, len(rows[0]))
	for i, heading := range rows[0] {
		if _, exists := columns[heading]; exists {
			t.Fatalf("导出表头重复：%q", heading)
		}
		columns[heading] = i
	}
	for name, want := range map[string]string{
		"备注": "主表", "备注 (3)": "A1", "备注 (2)": "原表后缀",
		"第 6 列 (2)": "无名列", "第 6 列": "原表占位名", "行号": "2",
	} {
		if i, exists := columns[name]; !exists || i >= len(rows[1]) || rows[1][i] != want {
			t.Fatalf("导出列 %q 缺少 %q：表头 %v，数据 %v", name, want, rows[0], rows[1])
		}
	}
	if i, exists := columns["电话"]; !exists || i >= len(rows[2]) || rows[2][i] != "13800001111" {
		t.Fatalf("第二个来源的电话列对齐错误：%v", rows[2])
	}
}
