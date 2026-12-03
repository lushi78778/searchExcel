package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lushi78778/searchExcel/src/sse"
	"github.com/lushi78778/searchExcel/src/xlsimport"
)

// ConvertDirectory 对尚未转换的 .xls 使用内置纯 Go 转换，单个文件不可用或无法解析时跳过并继续。
func (s *FileService) ConvertDirectory(dir string) error {
	_, _, err := s.convertDirectory(dir, nil)
	return err
}

func (s *FileService) convertDirectory(dir string, known []string) ([]string, int, error) {
	paths := []string{}
	seen := map[string]bool{}
	add := func(path string) {
		if strings.EqualFold(filepath.Ext(path), ".xls") && !seen[path] && ConvertedFile(path) == "" {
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
			add(path)
		}
		return nil
	})
	if err != nil || len(paths) == 0 {
		return nil, 0, err
	}
	started := time.Now()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	workers := min(workerCount("CONVERT_WORKERS", 2, 4), len(paths))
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
				output, err := s.convertGoFile(ctx, path)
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
	completed, skipped := 0, 0
	var outputs []string
	var firstErr error
	s.broker.Notify(sse.ProgressUpdate{Step: "converting", Total: len(paths), Message: fmt.Sprintf("内置转换（%d 协程），共 %d 个旧版 Excel…", workers, len(paths))})
	for result := range results {
		if firstErr != nil {
			continue
		}
		if result.err != nil {
			if skipFileError(result.err) {
				skipped++
				warnFileSkipped(s.broker, result.path, result.err)
			} else {
				firstErr = result.err
				cancel()
				continue
			}
		} else if result.output != "" {
			outputs = append(outputs, result.output)
		}
		completed++
		s.broker.Notify(sse.ProgressUpdate{Step: "converting", Total: len(paths), Processed: completed, Message: fmt.Sprintf("内置转换（%d 协程）：已检查 %d / %d 个文件，跳过 %d 个，耗时 %.1f 秒", workers, completed, len(paths), skipped, time.Since(started).Seconds())})
	}
	log.Printf("转换阶段：workers=%d files=%d skipped=%d elapsed=%.3fs", workers, len(paths), skipped, time.Since(started).Seconds())
	if firstErr != nil {
		return nil, skipped, firstErr
	}
	if err := s.ctx.Err(); err != nil {
		return nil, skipped, err
	}
	if completed != len(paths) {
		return nil, skipped, errors.New("旧版 Excel 转换未全部完成，原文件已保留")
	}
	return outputs, skipped, nil
}

func (s *FileService) convertGoFile(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if converted := ConvertedFile(path); converted != "" {
		return converted, nil
	}
	book, err := xlsimport.ReadFile(ctx, path)
	if err != nil {
		return "", goConversionError(path, classifyInputError(err))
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
	if err = os.WriteFile(path+".converted", []byte(filepath.Base(final)), 0644); err != nil {
		os.Remove(final)
		return "", err
	}
	return final, nil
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

// ConvertedFile 检查 .xls 对应的有效已转换 .xlsx 路径，未转换或无效时返回空字符串。
func ConvertedFile(path string) string {
	marker, err := os.ReadFile(path + ".converted")
	if err != nil || len(marker) == 0 || filepath.Base(string(marker)) != string(marker) {
		return ""
	}
	target := filepath.Join(filepath.Dir(path), string(marker))
	info, err := os.Stat(target)
	if err == nil && info.Mode().IsRegular() && strings.EqualFold(filepath.Ext(target), ".xlsx") {
		return target
	}
	return ""
}
