package service

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"searchExcel/internal/config"
	"searchExcel/internal/sse"
)

// 只跳过来源文件不可用的错误；解析损坏、磁盘写入失败等仍按原有事务规则处理。
func fileUnavailable(err error) bool {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return true
	}
	var code syscall.Errno
	if runtime.GOOS == "windows" && errors.As(err, &code) {
		// 共享/锁冲突，以及 Windows 返回的文件受感染或已被安全软件删除错误。
		return code == 32 || code == 33 || code == 225 || code == 226
	}
	return false
}

func warnUnavailable(b *sse.Broker, path string, err error) {
	name := filepath.Base(path)
	if relative, relErr := filepath.Rel(config.Conf.Paths.FilesPath, path); relErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		name = relative
	}
	reason := "文件无法访问"
	var code syscall.Errno
	switch {
	case errors.Is(err, os.ErrNotExist):
		reason = "文件已不存在，可能已被移动、删除或隔离"
	case runtime.GOOS == "windows" && errors.As(err, &code) && (code == 225 || code == 226):
		reason = "系统阻止访问或已删除该文件，请查看安全软件的处理记录"
	case runtime.GOOS == "windows" && errors.As(err, &code) && (code == 32 || code == 33):
		reason = "文件正被其他程序占用或锁定"
	case errors.Is(err, os.ErrPermission):
		reason = "文件访问被拒绝，请检查权限或安全软件的处理记录"
	}
	message := fmt.Sprintf("已跳过「%s」：%s", name, reason)
	log.Printf("%s：%v", message, err)
	if b != nil {
		b.Log("warning", message)
	}
}
