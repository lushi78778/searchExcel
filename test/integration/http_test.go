package integration

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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
