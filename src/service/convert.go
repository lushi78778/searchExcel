package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lushi78778/searchExcel/src/sse"
	"github.com/lushi78778/searchExcel/src/xlsimport"
)

// ConvertDirectory 转换新增或内容变化的 .xls，单个文件不可用或无法解析时跳过并继续。
func (s *FileService) ConvertDirectory(dir string) error {
	_, err := s.convertDirectory(dir, nil, s.worker)
	return err
}

type conversionBatch struct {
	outputs []string
	stale   map[string]bool
	skipped int
}

func (s *FileService) convertDirectory(dir string, known []string, worker fileWorker) (conversionBatch, error) {
	batch := conversionBatch{stale: map[string]bool{}}
	var paths []string
	seen := map[string]bool{}
	add := func(path string) {
		if strings.EqualFold(filepath.Ext(path), ".xls") && !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	// 保留解压清单中的路径，即使文件已经被删除，也能说明跳过原因。
	for _, path := range known {
		add(path)
	}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if path != dir && (d == nil || !d.IsDir()) && fileUnavailable(err) && (strings.EqualFold(filepath.Ext(path), ".xls") || strings.EqualFold(filepath.Ext(path), ".xlsx")) {
				add(path)
				return nil
			}
			return err
		}
		if d.IsDir() && path != dir && (d.Name() == "__MACOSX" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if !d.IsDir() && !strings.HasPrefix(d.Name(), "~$") && !strings.HasPrefix(d.Name(), "._") {
			if source, marker := strings.CutSuffix(path, ".converted"); marker && strings.EqualFold(filepath.Ext(source), ".xls") {
				if target := ConvertedFile(source); target != "" {
					batch.stale[canonicalIndexPath(target)] = true
				}
			}
			add(path)
		}
		return nil
	})
	if err != nil || len(paths) == 0 {
		return batch, err
	}
	started := time.Now()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	workers := min(workerCount("CONVERT_WORKERS", 8), len(paths))
	schedule := newResourceScheduler("CONVERT_WORKERS", 2, 8)
	worker, stop := worker.reuse(ctx, workers)
	defer stop()
	jobs := make(chan string)
	type result struct {
		path, output string
		err          error
	}
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := schedule.acquire(ctx); err != nil {
					return
				}
				output, err := s.convertGoFile(ctx, worker, path)
				schedule.release()
				select {
				case results <- result{path, output, err}:
				case <-ctx.Done():
					return
				}
				if err != nil && !skipFileError(err) {
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, path := range paths {
			select {
			case jobs <- path:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()
	completed := 0
	var firstErr error
	s.broker.Notify(sse.ProgressUpdate{Step: "converting", Total: len(paths), Message: fmt.Sprintf("内置转换（最多 %d 个任务），共 %d 个旧版 Excel…", workers, len(paths))})
	for result := range results {
		if firstErr != nil {
			continue
		}
		if result.err != nil {
			if skipFileError(result.err) {
				batch.skipped++
				warnFileSkipped(s.broker, result.path, result.err)
			} else {
				firstErr = result.err
				cancel()
				continue
			}
		} else if result.output != "" {
			delete(batch.stale, canonicalIndexPath(result.output))
			batch.outputs = append(batch.outputs, result.output)
		}
		completed++
		s.broker.Notify(sse.ProgressUpdate{Step: "converting", Total: len(paths), Processed: completed, Message: fmt.Sprintf("内置转换（最多 %d 个任务）：已检查 %d / %d 个文件，跳过 %d 个，耗时 %.1f 秒", workers, completed, len(paths), batch.skipped, time.Since(started).Seconds())})
	}
	log.Printf("转换阶段：workers_peak=%d workers_max=%d files=%d skipped=%d elapsed=%.3fs", schedule.peakWorkers(), workers, len(paths), batch.skipped, time.Since(started).Seconds())
	if firstErr != nil {
		return batch, firstErr
	}
	if err := s.ctx.Err(); err != nil {
		return batch, err
	}
	if completed != len(paths) {
		return batch, errors.New("旧版 Excel 转换未全部完成，原文件已保留")
	}
	return batch, nil
}

func (s *FileService) convertGoFile(ctx context.Context, worker fileWorker, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if worker.executable != "" {
		return s.convertInWorker(ctx, worker, path)
	}
	digest, err := xlsDigest(path)
	if err != nil {
		return "", goConversionError(path, classifyInputError(err))
	}
	converted, cachedDigest := convertedFile(path)
	if converted != "" && cachedDigest == digest {
		return converted, nil
	}
	book, err := xlsimport.ReadFile(ctx, path)
	if err != nil {
		return "", goConversionError(path, classifyInputError(err))
	}
	if converted != "" {
		if err := replaceConvertedFile(ctx, book, converted); err != nil {
			return "", goConversionError(path, err)
		}
		return converted, writeConversionMarker(path, converted, digest)
	}
	final := strings.TrimSuffix(path, filepath.Ext(path)) + ".xlsx"
	if _, err := os.Stat(final); err == nil {
		final = path + ".xlsx"
	}
	err = book.WriteXLSX(ctx, final)
	if errors.Is(err, os.ErrExist) && final != path+".xlsx" {
		final = path + ".xlsx"
		err = book.WriteXLSX(ctx, final)
	}
	if err != nil {
		return "", goConversionError(path, err)
	}
	if err = ctx.Err(); err != nil {
		os.Remove(final)
		return "", err
	}
	if err = writeConversionMarker(path, final, digest); err != nil {
		os.Remove(final)
		return "", err
	}
	return final, nil
}

func (s *FileService) convertInWorker(ctx context.Context, worker fileWorker, path string) (string, error) {
	converted, cachedDigest := convertedFile(path)
	work, err := os.MkdirTemp(filepath.Dir(path), ".xls-convert-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	staged := filepath.Join(work, filepath.Base(path)+".xlsx")
	result, err := worker.run(ctx, workerRequest{Operation: "convert", Source: path, Output: staged, Digest: cachedDigest}, nil, nil)
	if err != nil {
		return "", goConversionError(path, err)
	}
	if result.Digest == cachedDigest && converted != "" {
		return converted, nil
	}
	s.publish.Lock()
	defer s.publish.Unlock()
	final := converted
	if final == "" {
		final = strings.TrimSuffix(path, filepath.Ext(path)) + ".xlsx"
		if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
			final = path + ".xlsx"
		}
		if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
			if err == nil {
				err = os.ErrExist
			}
			return "", fmt.Errorf("转换产物无法写入「%s」：%w", filepath.Base(final), err)
		}
	}
	if err := os.Rename(staged, final); err != nil {
		return "", err
	}
	if err := writeConversionMarker(path, final, result.Digest); err != nil {
		if converted == "" {
			_ = os.Remove(final)
		}
		return "", err
	}
	return final, nil
}

func xlsDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, xlsimport.MaxFileBytes+1))
	if err != nil {
		return "", err
	}
	if size > xlsimport.MaxFileBytes {
		return "", xlsimport.ErrLimit
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func replaceConvertedFile(ctx context.Context, book *xlsimport.Workbook, target string) error {
	work, err := os.MkdirTemp(filepath.Dir(target), ".xls-convert-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	output := filepath.Join(work, "converted.xlsx")
	if err := book.WriteXLSX(ctx, output); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(output, target)
}

func writeConversionMarker(source, target, digest string) error {
	file, err := os.CreateTemp(filepath.Dir(source), ".xls-marker-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := io.WriteString(file, digest+"\n"+filepath.Base(target))
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), source+".converted")
}

func goConversionError(path string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if fileUnavailable(err) {
		return fmt.Errorf("无法处理「%s」：%w", filepath.Base(path), err)
	}
	return fmt.Errorf("「%s」内置转换未完成：%w；原文件已保留，可在 Excel 中另存为 .xlsx 后上传", filepath.Base(path), err)
}

// ConvertedFile 返回已有的转换产物路径，源文件是否发生变化由转换任务检查。
func ConvertedFile(path string) string {
	target, _ := convertedFile(path)
	return target
}

func convertedFile(path string) (string, string) {
	marker, err := os.ReadFile(path + ".converted")
	if err != nil {
		return "", ""
	}
	name, digest := string(marker), ""
	if hash, output, found := strings.Cut(name, "\n"); found && len(hash) == sha256.Size*2 {
		name, digest = output, hash
	}
	stem := strings.TrimSuffix(path, filepath.Ext(path))
	if name != filepath.Base(stem)+".xlsx" && name != filepath.Base(path)+".xlsx" {
		return "", ""
	}
	target := filepath.Join(filepath.Dir(path), name)
	if info, err := os.Lstat(target); err == nil && info.Mode().IsRegular() {
		return target, digest
	}
	return "", ""
}
