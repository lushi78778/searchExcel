package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"

	"github.com/lushi78778/searchExcel/src/sse"
	"github.com/lushi78778/searchExcel/src/xlsimport"
)

const FileWorkerFlag = "--file-worker"

type fileWorker struct {
	executable string
	prefix     []string
	stderr     *os.File
	idle       chan *workerProcess
	slots      chan struct{}
	poolCtx    context.Context
}

type workerFrame struct {
	Ready           bool                `json:",omitempty"`
	Done            bool                `json:",omitempty"`
	Failure         *workerFailure      `json:",omitempty"`
	Digest          string              `json:",omitempty"`
	Sheet           string              `json:",omitempty"`
	Header          string              `json:",omitempty"`
	Rows            []indexRow          `json:",omitempty"`
	ArchiveProgress *sse.ProgressUpdate `json:",omitempty"`
	ExtractedPaths  []string            `json:",omitempty"`
	ArchiveSkipped  int                 `json:",omitempty"`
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

// 子进程处理一定数量的请求后退出，释放解析不同大小工作簿时保留的堆内存。
const workerJobsPerProcess = 32

type workerRequest struct {
	Operation string
	Source    string
	Output    string `json:",omitempty"`
	Digest    string `json:",omitempty"`
}

type workerProcess struct {
	cmd      *exec.Cmd
	input    io.WriteCloser
	output   *json.Decoder
	jobs     int
	accepted bool
}

// reuse 在调用方指定的生命周期内复用子进程。已有池由创建它的调用方负责关闭。
func (w fileWorker) reuse(poolCtx context.Context, count int) (fileWorker, func()) {
	if w.executable == "" || w.idle != nil {
		return w, func() {}
	}
	idle := make(chan *workerProcess, count)
	w.idle = idle
	w.slots = make(chan struct{}, count)
	w.poolCtx = poolCtx
	// 调用方等待读取任务结束后才关闭该池。
	return w, func() {
		for {
			select {
			case p := <-idle:
				p.stop(false)
			default:
				return
			}
		}
	}
}

func (w fileWorker) start(ctx context.Context, operation string) (*workerProcess, error) {
	procCtx := ctx
	if w.poolCtx != nil {
		procCtx = w.poolCtx
	}
	args := append(append([]string(nil), w.prefix...), FileWorkerFlag)
	cmd := exec.CommandContext(procCtx, w.executable, args...)
	configureWorkerProcess(cmd)
	if w.stderr != nil {
		cmd.Stderr = w.stderr
	}
	if operation != "extract" {
		cmd.Env = append(cmd.Environ(), "GOMAXPROCS=1")
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		_ = stdout.Close()
		return nil, err
	}
	p := &workerProcess{cmd: cmd, input: input, output: json.NewDecoder(stdout)}
	log.Printf("启动文件处理子进程：PID=%d", cmd.Process.Pid)
	var frame workerFrame
	stopInterrupt := p.interruptOnCancel(ctx)
	err = p.output.Decode(&frame)
	stopInterrupt()
	if err != nil || !frame.Ready || ctx.Err() != nil {
		return nil, fmt.Errorf("文件处理子进程 PID=%d 启动后未就绪：%w", cmd.Process.Pid, errors.Join(io.ErrUnexpectedEOF, err, p.waitForExit()))
	}
	return p, nil
}

// 取消单次请求时只终止正在执行该请求的进程。同一池中的其他进程可继续使用。
func (p *workerProcess) interruptOnCancel(ctx context.Context) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = p.cmd.Process.Kill()
		close(done)
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

func (p *workerProcess) stop(abort bool) error {
	if abort {
		_ = p.cmd.Process.Kill()
	}
	_ = p.input.Close()
	return p.cmd.Wait()
}

// 协议中断后给进程短暂时间自行退出，以保留原始退出码和标准错误。
func (p *workerProcess) waitForExit() error {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	stopInterrupt := p.interruptOnCancel(ctx)
	defer stopInterrupt()
	return p.stop(false)
}

func (w fileWorker) run(ctx context.Context, req workerRequest, emit func(workerFrame) error) (workerFrame, error) {
	var p *workerProcess
	if w.idle != nil {
		select {
		case w.slots <- struct{}{}:
		case <-ctx.Done():
			return workerFrame{}, ctx.Err()
		}
		select {
		case p = <-w.idle:
		default:
		}
		defer func() {
			if p != nil {
				w.idle <- p
			}
			<-w.slots
		}()
	}
	for {
		if err := ctx.Err(); err != nil {
			return workerFrame{}, err
		}
		reused := p != nil
		if p == nil {
			var err error
			p, err = w.start(ctx, req.Operation)
			if err != nil {
				if ctx.Err() != nil {
					return workerFrame{}, ctx.Err()
				}
				return workerFrame{}, &workerSetupError{cause: fmt.Errorf("无法启动文件处理子进程：%w", err)}
			}
		}
		stopInterrupt := p.interruptOnCancel(ctx)
		result, err := p.exchange(req, emit)
		stopInterrupt()
		if err == nil && ctx.Err() == nil {
			p.jobs++
			if w.idle == nil || p.jobs >= workerJobsPerProcess {
				p.stop(false)
				p = nil
			}
			return result, result.Failure.err()
		}
		accepted := p.accepted
		pid := p.cmd.Process.Pid
		var interrupted *workerInterrupted
		disconnected := isWorkerDisconnect(err)
		var waitErr error
		if ctx.Err() == nil && (errors.As(err, &interrupted) || disconnected) {
			waitErr = p.waitForExit()
		} else {
			waitErr = p.stop(true)
		}
		p = nil
		log.Printf("文件处理异常结束：阶段=%s PID=%d 来源=%q 已接收=%t 请求错误=%v 退出状态=%v 取消=%v", req.Operation, pid, req.Source, accepted, err, waitErr, ctx.Err())
		if ctx.Err() != nil {
			return workerFrame{}, ctx.Err()
		}
		if !accepted && reused && disconnected {
			// 空闲子进程在确认接收前退出，可以由新进程重试本文件。
			continue
		}
		if interrupted != nil {
			interrupted.cause = errors.Join(interrupted.cause, waitErr)
			return workerFrame{}, interrupted
		}
		return workerFrame{}, &workerSetupError{cause: errors.Join(err, waitErr)}
	}
}

func isWorkerDisconnect(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, os.ErrClosed) {
		return true
	}
	var pathErr *os.PathError
	return errors.As(err, &pathErr) && pathErr.Op == "write"
}

func (p *workerProcess) exchange(req workerRequest, emit func(workerFrame) error) (workerFrame, error) {
	p.accepted = false
	log.Printf("文件处理开始：阶段=%s PID=%d 来源=%q", req.Operation, p.cmd.Process.Pid, req.Source)
	if err := json.NewEncoder(p.input).Encode(req); err != nil {
		return workerFrame{}, err
	}
	var frame workerFrame
	if err := p.output.Decode(&frame); err != nil {
		return workerFrame{}, err
	}
	if !frame.Ready {
		return workerFrame{}, errors.New("文件处理子进程未确认接收")
	}
	p.accepted = true
	for {
		frame = workerFrame{}
		if err := p.output.Decode(&frame); err != nil {
			return workerFrame{}, &workerInterrupted{stage: req.Operation, cause: err}
		}
		if frame.Done {
			return frame, nil
		}
		valid := req.Operation == "index" && len(frame.Rows) > 0 ||
			req.Operation == "extract" && (frame.ArchiveProgress != nil || len(frame.ExtractedPaths) > 0)
		if emit == nil || !valid {
			return workerFrame{}, &workerInterrupted{stage: req.Operation, cause: errors.New("文件处理子进程返回了无效的消息")}
		}
		if err := emit(frame); err != nil {
			return workerFrame{}, err
		}
	}
}

// RunFileWorker 通过标准输入和输出处理文件请求，HTTP 和 SQLite 由主进程负责。
func RunFileWorker(input io.Reader, output io.Writer) error {
	return serveFileWorker(input, output, handleWorkerRequest)
}

func serveFileWorker(input io.Reader, output io.Writer, handle func(workerRequest, *json.Encoder) workerFrame) error {
	reader := bufio.NewReader(input)
	encoder := json.NewEncoder(output)
	if err := encoder.Encode(workerFrame{Ready: true}); err != nil {
		return err
	}
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF && len(line) == 0 {
			return nil
		}
		if err != nil {
			return err
		}
		var req workerRequest
		if err := json.Unmarshal(line, &req); err != nil {
			return err
		}
		if err := encoder.Encode(workerFrame{Ready: true}); err != nil {
			return err
		}
		result := handle(req, encoder)
		if err := encoder.Encode(result); err != nil {
			return err
		}
	}
}

func handleWorkerRequest(req workerRequest, encoder *json.Encoder) workerFrame {
	ctx := context.Background()
	result := workerFrame{Done: true}
	var err error
	switch req.Operation {
	case "extract":
		reporter := &workerArchiveReporter{encoder: encoder}
		var paths []string
		paths, result.ArchiveSkipped, err = extractExcelPaths(req.Source, req.Output, &ArchiveBudget{ctx: ctx, broker: reporter, trace: true, privateBatch: true})
		if err == nil {
			err = reporter.err
		}
		if err == nil {
			for group := range slices.Chunk(paths, 64) {
				if err = encoder.Encode(workerFrame{ExtractedPaths: group}); err != nil {
					break
				}
			}
		}
	case "index":
		err = readIndexFile(ctx, req.Source, req.Output, func(batch indexBatch) error {
			return encoder.Encode(workerFrame{Sheet: batch.sheet, Header: batch.header, Rows: batch.rows})
		})
	case "convert":
		result.Digest, err = xlsDigest(req.Source)
		if err != nil {
			err = classifyInputError(err)
		} else if result.Digest != req.Digest {
			var book *xlsimport.Workbook
			book, err = xlsimport.ReadFile(ctx, req.Source)
			if err != nil {
				err = classifyInputError(err)
			} else {
				err = book.WriteXLSX(ctx, req.Output)
			}
		}
	default:
		err = errors.New("文件处理子进程操作无效")
	}
	result.Failure = encodeWorkerFailure(err)
	return result
}

type workerArchiveReporter struct {
	encoder *json.Encoder
	err     error
}

func (r *workerArchiveReporter) Notify(update sse.ProgressUpdate) {
	if r.err == nil {
		r.err = r.encoder.Encode(workerFrame{ArchiveProgress: &update})
	}
}

func (r *workerArchiveReporter) Log(level, message string) {
	r.Notify(sse.ProgressUpdate{Level: level, Message: message})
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
