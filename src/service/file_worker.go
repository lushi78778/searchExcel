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
	"syscall"

	"github.com/lushi78778/searchExcel/src/xlsimport"
)

const FileWorkerFlag = "--file-worker"

type fileWorker struct {
	executable string
	prefix     []string
	idle       chan *workerProcess
	slots      chan struct{}
	poolCtx    context.Context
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

// Recycle to release retained heap after batches of workbooks of mixed sizes.
const workerJobsPerProcess = 32

type workerRequest struct {
	Operation string
	Source    string
	Output    string `json:",omitempty"`
	Digest    string `json:",omitempty"`
	Size      int64  `json:",omitempty"`
}

type workerProcess struct {
	cmd      *exec.Cmd
	input    io.WriteCloser
	output   *json.Decoder
	jobs     int
	accepted bool
}

// reuse 返回可跨阶段复用的子进程池；若已有容量足够的池则直接沿用，不重复启停进程。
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

func (w fileWorker) start(ctx context.Context) (*workerProcess, error) {
	procCtx := ctx
	if w.poolCtx != nil {
		procCtx = w.poolCtx
	}
	args := append(append([]string(nil), w.prefix...), FileWorkerFlag)
	cmd := exec.CommandContext(procCtx, w.executable, args...)
	cmd.Stderr = os.Stderr
	cmd.Env = append(cmd.Environ(), "GOMAXPROCS=1")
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
	var frame workerFrame
	stopInterrupt := p.interruptOnCancel(ctx)
	err = p.output.Decode(&frame)
	stopInterrupt()
	if err != nil || !frame.Ready || ctx.Err() != nil {
		return nil, fmt.Errorf("文件处理子进程启动后未就绪：%w", errors.Join(err, p.stop(true), io.ErrUnexpectedEOF))
	}
	log.Printf("启动文件处理子进程：PID=%d", cmd.Process.Pid)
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

type workerPayloadError struct{ cause error }

func (e *workerPayloadError) Error() string { return e.cause.Error() }
func (e *workerPayloadError) Unwrap() error { return e.cause }

type zipPayload struct{ io.Reader }

func (r zipPayload) Read(buf []byte) (int, error) {
	n, err := r.Reader.Read(buf)
	if err != nil && err != io.EOF {
		err = &workerPayloadError{cause: err}
	}
	return n, err
}

func (w fileWorker) run(ctx context.Context, req workerRequest, input io.Reader, emit func(workerFrame) error) (workerFrame, error) {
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
			p, err = w.start(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return workerFrame{}, ctx.Err()
				}
				return workerFrame{}, &workerSetupError{cause: fmt.Errorf("无法启动文件处理子进程：%w", err)}
			}
		}
		stopInterrupt := p.interruptOnCancel(ctx)
		result, err := p.exchange(req, input, emit)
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
		waitErr := p.stop(true)
		p = nil
		if ctx.Err() != nil {
			return workerFrame{}, ctx.Err()
		}
		var payloadErr *workerPayloadError
		if errors.As(err, &payloadErr) {
			return workerFrame{}, payloadErr
		}
		if !accepted && reused && isWorkerDisconnect(err) {
			// The idle process died before it could accept this file.
			continue
		}
		if accepted && isWorkerDisconnect(err) {
			return workerFrame{}, &workerInterrupted{stage: req.Operation, cause: errors.Join(err, waitErr)}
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

func (p *workerProcess) exchange(req workerRequest, input io.Reader, emit func(workerFrame) error) (workerFrame, error) {
	p.accepted = false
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
	log.Printf("文件处理：阶段=%s PID=%d 来源=%q", req.Operation, p.cmd.Process.Pid, req.Source)
	if input != nil {
		n, err := io.CopyBuffer(p.input, zipPayload{input}, make([]byte, 256<<10))
		if err != nil {
			return workerFrame{}, err
		}
		if n != req.Size {
			return workerFrame{}, &workerPayloadError{cause: errors.New("解压条目长度与压缩包记录不符")}
		}
	}
	for {
		frame = workerFrame{}
		if err := p.output.Decode(&frame); err != nil {
			return workerFrame{}, err
		}
		if frame.Done {
			return frame, nil
		}
		if emit == nil || len(frame.Rows) == 0 {
			return workerFrame{}, errors.New("文件处理子进程返回了无效的消息")
		}
		if err := emit(frame); err != nil {
			return workerFrame{}, err
		}
	}
}

// RunFileWorker processes streamed requests without opening HTTP or SQLite.
func RunFileWorker(input io.Reader, output io.Writer) error {
	return serveFileWorker(input, output, handleWorkerRequest)
}

func serveFileWorker(input io.Reader, output io.Writer, handle func(workerRequest, io.Reader, *json.Encoder) workerFrame) error {
	// Each request is a JSON line followed by exactly Size bytes for ZIP entries.
	reader := bufio.NewReaderSize(input, 256<<10)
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
		if req.Size < 0 || req.Size > MaxExpandedBytes || (req.Size != 0 && req.Operation != "extract") {
			return errors.New("解压文件长度无效")
		}
		if err := encoder.Encode(workerFrame{Ready: true}); err != nil {
			return err
		}
		payload := &io.LimitedReader{R: reader, N: req.Size}
		result := handle(req, payload, encoder)
		// A rejected target still has a payload to drain before the next request.
		if _, err := io.Copy(io.Discard, payload); err != nil {
			return err
		}
		if payload.N != 0 {
			return io.ErrUnexpectedEOF
		}
		if err := encoder.Encode(result); err != nil {
			return err
		}
	}
}

func handleWorkerRequest(req workerRequest, payload io.Reader, encoder *json.Encoder) workerFrame {
	ctx := context.Background()
	result := workerFrame{Done: true}
	var err error
	switch req.Operation {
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
	case "extract":
		err = copyArchiveEntry(payload, req.Source, req.Size)
	default:
		err = errors.New("文件处理子进程操作无效")
	}
	result.Failure = encodeWorkerFailure(err)
	return result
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
