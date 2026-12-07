package app

import (
	"context"
	"errors"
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
func Run(ctx context.Context, configPath, version, status string) error {
	disableConsoleQuickEdit()
	var diagnosticFile *os.File
	if runtime.GOOS == "windows" {
		diagnosticFile = startDiagnostics()
	}
	log.Printf("网页服务启动：版本=%s 状态=%s PID=%d Go=%s 平台=%s/%s", version, status, os.Getpid(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
	if limit := service.ApplyAdaptiveMemoryLimit(false); limit > 0 {
		log.Printf("低配内存保护：主进程软内存上限=%dMiB", limit>>20)
	}
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	config.Init(configPath)

	broker := sse.GetBroker()
	broker.Start()

	searchSvc := service.NewSearcherService()
	defer searchSvc.Close()
	if err := searchSvc.RecoverPendingClear(); err != nil {
		return fmt.Errorf("无法恢复上一次清空操作：%w", err)
	}
	if err := searchSvc.RecoverPendingBatchDelete(); err != nil {
		return fmt.Errorf("无法恢复上一次批次删除：%w", err)
	}
	indexSvc := service.NewIndexerService(searchSvc, broker)
	indexSvc.SetContext(ctx)
	fileSvc := service.NewFileService(indexSvc, broker)
	if runtime.GOOS == "windows" {
		executable, err := os.Executable()
		if err != nil {
			return fmt.Errorf("无法定位文件处理子进程：%w", err)
		}
		fileSvc.UseFileWorkers(executable, diagnosticFile)
		log.Print("已启用 ZIP 解压和逐文件处理子进程。")
	}

	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	engine.Use(gin.Logger(), gin.RecoveryWithWriter(log.Writer()))
	_ = engine.SetTrustedProxies(nil)
	handler.RegisterRoutes(engine, fileSvc, searchSvc, broker)

	listener, err := ListenHTTP(config.Conf.Server.Port)
	if err != nil {
		return fmt.Errorf("无法启动服务：%w", err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	log.Printf("网页服务已监听：%s", url)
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

	var serveErr error
	select {
	case <-ctx.Done():
		log.Printf("收到停止信号：%v", context.Cause(ctx))
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr = fmt.Errorf("网页服务异常停止：%w", err)
		}
		cancel()
	}

	shutdown, done := context.WithTimeout(context.Background(), 2*time.Second)
	defer done()
	_ = httpServer.Shutdown(shutdown)
	_ = httpServer.Close()
	service.WaitForJobs()
	log.Println("网页服务已停止，后台任务已结束。")
	return serveErr
}
