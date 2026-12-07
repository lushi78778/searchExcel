package app

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"
)

func openDiagnosticFile(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("searchExcel-%s-%d-*.log", time.Now().Format("20060102-150405"), os.Getpid())
	return os.CreateTemp(dir, name)
}

// startDiagnostics 打开每次运行独立的日志。文件由进程退出时关闭，
// 让主 goroutine 发生 panic 并执行完 defer 后，运行时仍能写入崩溃信息。
func startDiagnostics() *os.File {
	dir, err := filepath.Abs("logs")
	var file *os.File
	if err == nil {
		file, err = openDiagnosticFile(dir)
	}
	if err != nil {
		log.Printf("无法在程序运行目录创建诊断日志：%v", err)
		file, err = openDiagnosticFile(filepath.Join(os.TempDir(), "searchExcel", "logs"))
		if err != nil {
			log.Printf("无法在临时目录创建诊断日志：%v", err)
			return nil
		}
	}
	// 不使用用户态缓冲，强制结束进程后仍可查看此前写入的记录。
	log.SetOutput(io.MultiWriter(file, log.Writer()))
	log.Printf("诊断日志：%s", file.Name())
	if err := debug.SetCrashOutput(file, debug.CrashOptions{}); err != nil {
		log.Printf("无法启用 Go 运行时崩溃日志：%v", err)
	}
	return file
}
