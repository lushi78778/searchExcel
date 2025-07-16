package cmd

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"searchExcel/internal/config"
	"searchExcel/internal/controller"
	"searchExcel/internal/service"
	"searchExcel/internal/sse"

	"github.com/gin-gonic/gin"
)

func Run(ctx context.Context) {
	config.Init()
	sseBroker := sse.GetBroker()
	sseBroker.Start()
	server := gin.Default()
	server.Static("/static", "./web/static")
	server.LoadHTMLGlob("web/templates/*")
	registerRoutes(server)
	port := config.Conf.Server.Port
	listenAddr := fmt.Sprintf(":%s", port)
	fmt.Println("========================================")
	fmt.Println("   searchExcel is starting...")
	fmt.Printf("   Open your browser and navigate to: http://127.0.0.1%s\n", listenAddr)
	fmt.Println("========================================")
	err := server.Run(listenAddr)
	if err != nil {
		log.Fatalf("Server start failed: %v", err)
	}
}

func registerRoutes(r *gin.Engine) {
	// 建立 Services
	sseBroker := sse.GetBroker()
	ss := service.NewSearcherService()
	is := service.NewIndexerService(ss)
	fs := service.NewFileService(is, sseBroker)

	// 建立 Controllers
	uc := controller.NewUploadController(fs)
	sc := controller.NewSearchController(ss)
	sysC := controller.NewSystemController(fs, ss)

	// 基礎路由
	r.GET("/", func(c *gin.Context) {
		c.HTML(http.StatusOK, "index.html", nil)
	})

	// API 路由群組
	api := r.Group("/api")
	{
		api.POST("/upload/zip", uc.UploadZipFile)
		api.POST("/search", sc.Search)
		api.POST("/system/rebuild", sysC.RebuildIndex)
		api.POST("/system/clear", sysC.ClearAllData)
		api.GET("/download", sysC.DownloadFile)
		api.GET("/system/progress", sysC.StreamProgress)
	}
}
