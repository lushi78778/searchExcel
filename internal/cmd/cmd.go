package cmd

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"searchExcel/internal/config"
	"searchExcel/internal/controller"
	"searchExcel/internal/service"
	"searchExcel/internal/sse"
)

func Run(ctx context.Context) {
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	config.Init()
	sseBroker := sse.GetBroker()
	sseBroker.Start()
	gin.SetMode(gin.ReleaseMode)
	server := gin.Default()
	server.SetTrustedProxies(nil)
	server.Static("/static", "./web/static")
	server.LoadHTMLGlob("web/templates/*")
	ss := registerRoutes(server, ctx)
	port := config.Conf.Server.Port
	listenAddr := fmt.Sprintf(":%s", port)
	fmt.Println("========================================")
	fmt.Println("   Excel 搜索工具正在启动…")
	fmt.Printf("   请打开浏览器访问： http://127.0.0.1%s\n", listenAddr)
	fmt.Println("========================================")
	httpServer := &http.Server{Addr: listenAddr, Handler: server, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- httpServer.ListenAndServe() }()
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Printf("服务启动失败：%v", err)
		}
		cancel()
	}
	shutdown, done := context.WithTimeout(context.Background(), 2*time.Second)
	defer done()
	httpServer.Shutdown(shutdown)
	httpServer.Close()
	service.WaitForJobs()
	ss.GetDB().Close()
	log.Println("后台任务已停止，未完成的索引事务已回滚，上传文件已保留。")
}

func registerRoutes(r *gin.Engine, ctx context.Context) *service.SearcherService {
	// 创建业务服务，并将停止信号传递给后台任务。
	sseBroker := sse.GetBroker()
	ss := service.NewSearcherService()
	is := service.NewIndexerService(ss)
	is.SetContext(ctx)
	fs := service.NewFileService(is, sseBroker)

	// 创建接口控制器。
	uc := controller.NewUploadController(fs)
	sc := controller.NewSearchController(ss)
	sysC := controller.NewSystemController(fs, ss)

	// 注册首页。
	r.GET("/", func(c *gin.Context) {
		c.HTML(http.StatusOK, "index.html", nil)
	})

	// 注册文件、搜索、管理和进度接口。
	api := r.Group("/api")
	{
		api.GET("/system/status", sysC.Status)
		api.POST("/upload/zip", uc.UploadZipFile)
		api.POST("/search", sc.Search)
		api.POST("/system/rebuild", sysC.RebuildIndex)
		api.POST("/system/clear", sysC.ClearAllData)
		api.GET("/download", sysC.DownloadFile)
		api.GET("/system/progress", sysC.StreamProgress)
	}
	return ss
}
