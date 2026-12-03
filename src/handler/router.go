package handler

import (
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"

	"github.com/lushi78778/searchExcel/resources"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

// RegisterRoutes 挂载前端资源（默认使用内嵌 resources.Assets，可通过 WEB_DIR 覆盖本地目录）并注册 API 路由。
func RegisterRoutes(r *gin.Engine, fsSvc *service.FileService, searchSvc *service.SearcherService, broker *sse.Broker) {
	if webDir := os.Getenv("WEB_DIR"); webDir != "" {
		r.Static("/static", filepath.Join(webDir, "static"))
		r.LoadHTMLGlob(filepath.Join(webDir, "templates", "*"))
	} else {
		tmpl := template.Must(template.ParseFS(resources.Assets, "templates/*"))
		r.SetHTMLTemplate(tmpl)
		staticFS, err := fs.Sub(resources.Assets, "static")
		if err != nil {
			panic(err)
		}
		r.StaticFS("/static", http.FS(staticFS))
	}

	uploadH := NewUploadHandler(fsSvc)
	searchH := NewSearchHandler(searchSvc)
	systemH := NewSystemHandler(fsSvc, searchSvc, broker)

	r.GET("/", func(c *gin.Context) {
		c.HTML(http.StatusOK, "index.html", nil)
	})

	api := r.Group("/api")
	{
		api.GET("/system/status", systemH.Status)
		api.POST("/upload/zip", uploadH.UploadZipFile)
		api.POST("/search", searchH.Search)
		api.POST("/system/rebuild", systemH.RebuildIndex)
		api.POST("/system/clear", systemH.ClearAllData)
		api.GET("/download", systemH.DownloadFile)
		api.GET("/system/progress", systemH.StreamProgress)
	}
}
