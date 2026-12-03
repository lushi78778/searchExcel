package integration

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/handler"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

// 保证规范化后仍通过下载接口检查，不放宽文件根目录限制。
func TestPathAliasesDoNotBypassDownloadBoundary(t *testing.T) {
	root := t.TempDir()
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = filepath.Join(root, "files")
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	os.MkdirAll(config.Conf.Paths.FilesPath, 0755)
	outside := filepath.Join(root, "outside.xlsx")
	os.WriteFile(outside, []byte("test"), 0644)
	ss := testSearcher(t)
	broker := sse.NewBroker()
	engine := gin.New()
	handler.RegisterRoutes(engine, service.NewFileService(service.NewIndexerService(ss, broker), broker), ss, broker)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download?path="+outside, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("越界下载未拒绝：%d", rec.Code)
	}
}
