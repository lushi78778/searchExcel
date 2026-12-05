package handler

import (
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/lushi78778/searchExcel/resources"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

// RegisterRoutes 挂载前端资源（默认使用内嵌 resources.Assets，可通过 WEB_DIR 覆盖本地目录）并注册 API 路由。
func RegisterRoutes(r *gin.Engine, fsSvc *service.FileService, searchSvc *service.SearcherService, broker *sse.Broker) {
	r.Use(localRequestGuard())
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
		api.POST("/search/export", searchH.ExportXLSX)
		api.POST("/system/rebuild", systemH.RebuildIndex)
		api.POST("/system/clear", systemH.ClearAllData)
		api.GET("/system/batches", systemH.ListBatches)
		api.POST("/system/batches/delete", systemH.DeleteBatch)
		api.GET("/download", systemH.DownloadFile)
		api.GET("/system/progress", systemH.StreamProgress)
	}
}

const maxJSONBodyBytes int64 = 256 << 10

func localRequestGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		if !inContainer() && !isAllowedLocalHost(c.Request) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "仅允许通过本机回环地址访问服务"})
			return
		}
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			if fetchSite := c.GetHeader("Sec-Fetch-Site"); fetchSite != "" && fetchSite != "same-origin" && fetchSite != "none" {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "已拦截跨站请求，请在搜表页面内操作"})
				return
			}
			if origin := c.GetHeader("Origin"); origin != "" {
				parsed, err := url.Parse(origin)
				if err != nil || parsed.Host == "" || !strings.EqualFold(parsed.Host, c.Request.Host) {
					c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "已拦截跨站请求，请在搜表页面内操作"})
					return
				}
			}
			if referer := c.GetHeader("Referer"); referer != "" {
				parsed, err := url.Parse(referer)
				if err != nil || parsed.Host == "" || !strings.EqualFold(parsed.Host, c.Request.Host) {
					c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "已拦截跨站请求，请在搜表页面内操作"})
					return
				}
			}
			if c.Request.Method == http.MethodPost {
				if c.GetHeader("X-Requested-With") != "searchExcel" {
					c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "已拦截跨站请求，请在搜表页面内操作"})
					return
				}
				if c.Request.URL.Path != "/api/upload/zip" && c.Request.Body != nil {
					c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxJSONBodyBytes)
				}
			}
		}
		c.Next()
	}
}

func inContainer() bool {
	_, err := os.Stat("/.dockerenv")
	return err == nil
}

func isAllowedLocalHost(req *http.Request) bool {
	host := req.Host
	if h, _, err := net.SplitHostPort(req.Host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}
