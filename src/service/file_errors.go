package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/sse"
	"github.com/lushi78778/searchExcel/src/xlsimport"
)

// inputFileError 标记来源表格的解析错误，与数据库、目标文件写入等系统错误区分。
type inputFileError struct{ cause error }

func (e *inputFileError) Error() string { return e.cause.Error() }
func (e *inputFileError) Unwrap() error { return e.cause }

func classifyInputError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var pathError *os.PathError
	// 文件系统错误保留原类型，明确不可访问时才能跳过，其他系统错误仍终止任务。
	if errors.As(err, &pathError) {
		return err
	}
	return &inputFileError{cause: err}
}

func skipFileError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var setup *workerSetupError
	if errors.As(err, &setup) {
		return false
	}
	var inputError *inputFileError
	var interrupted *workerInterrupted
	return fileUnavailable(err) || errors.As(err, &inputError) || errors.As(err, &interrupted) || errors.Is(err, xlsimport.ErrMalformed) || errors.Is(err, xlsimport.ErrUnsupported) || errors.Is(err, xlsimport.ErrLimit)
}

// fileUnavailable 识别文件缺失、拒绝访问或被占用的系统错误。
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

func warnFileSkipped(b *sse.Broker, path string, err error) {
	name := filepath.Base(path)
	if relative, relErr := filepath.Rel(config.Conf.Paths.FilesPath, path); relErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		name = relative
	}
	reason := "文件无法访问"
	var code syscall.Errno
	var inputError *inputFileError
	var interrupted *workerInterrupted
	switch {
	case errors.As(err, &interrupted):
		reason = interrupted.Error() + "；请核对系统事件或安全软件的处理记录"
	case errors.Is(err, os.ErrNotExist):
		reason = "文件已不存在，可能已被移动、删除或隔离"
	case runtime.GOOS == "windows" && errors.As(err, &code) && (code == 225 || code == 226):
		reason = "系统阻止访问或已删除该文件，请查看安全软件的处理记录"
	case runtime.GOOS == "windows" && errors.As(err, &code) && (code == 32 || code == 33):
		reason = "文件正被其他程序占用或锁定"
	case errors.Is(err, os.ErrPermission):
		reason = "文件访问被拒绝，请检查权限或安全软件的处理记录"
	case errors.As(err, &inputError):
		reason = "无法解析表格：" + inputError.cause.Error() + "；原文件已保留"
	case errors.Is(err, xlsimport.ErrMalformed) || errors.Is(err, xlsimport.ErrUnsupported) || errors.Is(err, xlsimport.ErrLimit):
		reason = "无法读取表格：" + err.Error() + "；原文件已保留"
	}
	message := fmt.Sprintf("已跳过「%s」：%s", name, reason)
	log.Printf("%s：%v", message, err)
	if b != nil {
		b.Log("warning", message)
	}
}
