package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"

	"github.com/lushi78778/searchExcel/src/xlsimport"
)

const FileWorkerFlag = "--file-worker"

type fileWorker struct {
	executable string
	prefix     []string
}

type workerFrame struct {
	Ready   bool           `json:",omitempty"`
	Done    bool           `json:",omitempty"`
	Failure *workerFailure `json:",omitempty"`
	Digest  string         `json:",omitempty"`
	Sheet   string         `json:",omitempty"`
	Header  string         `json:",omitempty"`
	Rows    []indexRow     `json:",omitempty"`
}

type workerFailure struct {
	Message string
	Kind    string `json:",omitempty"`
	Code    uint32 `json:",omitempty"`
}

type workerInterrupted struct {
	stage string
	cause error
}

type workerSetupError struct{ cause error }

func (e *workerSetupError) Error() string { return e.cause.Error() }
func (e *workerSetupError) Unwrap() error { return e.cause }

func (e *workerInterrupted) Error() string {
	stage := map[string]string{"extract": "解压", "convert": "转换", "index": "读取索引"}[e.stage]
	return fmt.Sprintf("%s子进程中断：%v", stage, e.cause)
}

func (w fileWorker) run(ctx context.Context, operation, source string, options []string, input io.Reader, emit func(workerFrame) error) (workerFrame, error) {
	args := slices.Concat(w.prefix, []string{FileWorkerFlag, operation, source}, options)
	cmd := exec.CommandContext(ctx, w.executable, args...)
	cmd.Stdin = input
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return workerFrame{}, &workerSetupError{cause: err}
	}
	if err := cmd.Start(); err != nil {
		return workerFrame{}, &workerSetupError{cause: fmt.Errorf("无法启动文件处理子进程：%w", err)}
	}
	log.Printf("文件处理：阶段=%s PID=%d 来源=%q", operation, cmd.Process.Pid, source)
	decoder := json.NewDecoder(stdout)
	ready := false
	var result workerFrame
	var receiveErr error
	for {
		var frame workerFrame
		if err := decoder.Decode(&frame); err != nil {
			if !errors.Is(err, io.EOF) {
				receiveErr = err
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					_ = cmd.Process.Kill()
				}
			}
			break
		}
		switch {
		case !ready && frame.Ready:
			ready = true
		case ready && !result.Done && frame.Done:
			result = frame
		case ready && !result.Done && emit != nil && len(frame.Rows) > 0:
			receiveErr = emit(frame)
		default:
			receiveErr = errors.New("文件处理子进程返回了无效的消息")
		}
		if receiveErr != nil {
			_ = cmd.Process.Kill()
			break
		}
	}
	waitErr := cmd.Wait()
	if err := ctx.Err(); err != nil {
		return workerFrame{}, err
	}
	if !ready {
		return workerFrame{}, &workerSetupError{cause: fmt.Errorf("文件处理子进程启动后未就绪：%w", errors.Join(waitErr, receiveErr, io.ErrUnexpectedEOF))}
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) && (receiveErr == nil || errors.Is(receiveErr, io.ErrUnexpectedEOF)) {
		return workerFrame{}, &workerInterrupted{stage: operation, cause: exitErr}
	}
	if receiveErr != nil || waitErr != nil {
		return workerFrame{}, errors.Join(receiveErr, waitErr)
	}
	if !result.Done {
		return workerFrame{}, &workerInterrupted{stage: operation, cause: io.ErrUnexpectedEOF}
	}
	return result, result.Failure.err()
}

// RunFileWorker runs one operation without starting HTTP or opening SQLite.
func RunFileWorker(args []string, input io.Reader, output io.Writer) error {
	if len(args) < 2 {
		return errors.New("文件处理子进程参数无效")
	}
	operation, source := args[0], args[1]
	want := map[string]int{"index": 3, "extract": 3, "convert": 4}
	if len(args) != want[operation] {
		return errors.New("文件处理子进程参数无效")
	}
	encoder := json.NewEncoder(output)
	if err := encoder.Encode(workerFrame{Ready: true}); err != nil {
		return err
	}
	ctx := context.Background()
	result := workerFrame{Done: true}
	var err error
	switch operation {
	case "index":
		err = readIndexFile(ctx, source, args[2], func(batch indexBatch) error {
			return encoder.Encode(workerFrame{Sheet: batch.sheet, Header: batch.header, Rows: batch.rows})
		})
	case "convert":
		result.Digest, err = xlsDigest(source)
		if err != nil {
			err = classifyInputError(err)
		} else if result.Digest != args[3] {
			var book *xlsimport.Workbook
			book, err = xlsimport.ReadFile(ctx, source)
			if err != nil {
				err = classifyInputError(err)
			} else {
				err = book.WriteXLSX(ctx, args[2])
			}
		}
	case "extract":
		var size int64
		size, err = strconv.ParseInt(args[2], 10, 64)
		if err == nil && size >= 0 && size <= MaxExpandedBytes {
			err = copyArchiveEntry(input, source, size)
		} else {
			err = errors.New("解压文件长度无效")
		}
	}
	result.Failure = encodeWorkerFailure(err)
	return encoder.Encode(result)
}

func encodeWorkerFailure(err error) *workerFailure {
	if err == nil {
		return nil
	}
	failure := &workerFailure{Message: err.Error()}
	var code syscall.Errno
	switch {
	case fileUnavailable(err) && errors.As(err, &code):
		failure.Kind, failure.Code = "system", uint32(code)
	case errors.Is(err, os.ErrNotExist):
		failure.Kind = "missing"
	case errors.Is(err, os.ErrPermission):
		failure.Kind = "permission"
	case skipFileError(err):
		failure.Kind = "input"
	}
	return failure
}

func (f *workerFailure) err() error {
	if f == nil {
		return nil
	}
	message := errors.New(f.Message)
	switch f.Kind {
	case "system":
		return errors.Join(message, syscall.Errno(f.Code))
	case "missing":
		return errors.Join(message, os.ErrNotExist)
	case "permission":
		return errors.Join(message, os.ErrPermission)
	case "input":
		return &inputFileError{cause: message}
	default:
		return message
	}
}
