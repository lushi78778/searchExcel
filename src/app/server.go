package app

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/handler"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

// Run 装配业务服务、挂载路由、启动 HTTP 服务并处理优雅停机。
func Run(ctx context.Context, configPath string) {
	disableConsoleQuickEdit()
	if limit := service.ApplyAdaptiveMemoryLimit(false); limit > 0 {
		log.Printf("低配内存保护：主进程软内存上限=%dMiB", limit>>20)
	}
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	config.Init(configPath)

	broker := sse.GetBroker()
	broker.Start()

	searchSvc := service.NewSearcherService()
	if err := searchSvc.RecoverPendingClear(); err != nil {
		log.Printf("无法恢复上一次清空操作：%v", err)
		_ = searchSvc.Close()
		return
	}
	if err := searchSvc.RecoverPendingBatchDelete(); err != nil {
		log.Printf("无法恢复上一次批次删除：%v", err)
		_ = searchSvc.Close()
		return
	}
	indexSvc := service.NewIndexerService(searchSvc, broker)
	indexSvc.SetContext(ctx)
	fileSvc := service.NewFileService(indexSvc, broker)
	if runtime.GOOS == "windows" {
		executable, err := os.Executable()
		if err != nil {
			log.Printf("无法定位文件处理子进程：%v", err)
			_ = searchSvc.Close()
			return
		}
		fileSvc.UseFileWorkers(executable)
		log.Printf("网页服务 PID=%d，已启用逐文件处理子进程。", os.Getpid())
	}

	gin.SetMode(gin.ReleaseMode)
	engine := gin.Default()
	_ = engine.SetTrustedProxies(nil)
	handler.RegisterRoutes(engine, fileSvc, searchSvc, broker)

	listener, err := ListenHTTP(config.Conf.Server.Port)
	if err != nil {
		log.Printf("无法启动服务：%v", err)
		_ = searchSvc.Close()
		return
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	fmt.Println("========================================")
	fmt.Println("   Excel 搜索工具正在启动…")
	if inContainer() {
		fmt.Println("   服务已就绪，请使用启动脚本显示的访问地址。")
	} else {
		fmt.Printf("   访问地址： %s\n", url)
	}
	fmt.Println("========================================")

	httpServer := &http.Server{
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- httpServer.Serve(listener) }()
	if shouldOpenBrowser() {
		go func() {
			browserCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			defer stop()
			if err := openBrowser(browserCtx, url); err != nil {
				log.Printf("未能自动打开浏览器，请访问：%s", url)
			}
		}()
	}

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
	_ = httpServer.Shutdown(shutdown)
	_ = httpServer.Close()
	service.WaitForJobs()
	_ = searchSvc.Close()
	log.Println("后台任务已停止，未完成的索引事务已回滚，上传文件已保留。")
}
