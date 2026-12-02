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

	"searchExcel/internal/sse"
	"searchExcel/internal/xlsimport"
)

// ConvertDirectory 扫描目录中尚未转换的 .xls 文件，并发调用内置纯 Go 转换器生成检索用 .xlsx。
func (s *FileService) ConvertDirectory(dir string) error {
	var paths []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != dir && (d.Name() == "__MACOSX" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(path), ".xls") || strings.HasPrefix(d.Name(), "~$") || strings.HasPrefix(d.Name(), "._") {
			return nil
		}
		if ConvertedFile(path) != "" {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil || len(paths) == 0 {
		return err
	}

	started := time.Now()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	workers := min(workerCount("CONVERT_WORKERS", 2, 4), len(paths))
	jobs := make(chan []string)
	results := make(chan struct {
		n   int
		err error
	}, workers)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range jobs {
				if ctx.Err() != nil {
					return
				}
				err := s.convertGoBatch(ctx, batch)
				select {
				case results <- struct {
					n   int
					err error
				}{len(batch), err}:
				case <-ctx.Done():
					return
				}
				if err != nil {
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for i := 0; i < len(paths); i++ {
			select {
			case jobs <- paths[i : i+1]:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()

	completed := 0
	var firstErr error
	s.broker.Notify(sse.ProgressUpdate{
		Step:    "converting",
		Total:   len(paths),
		Message: fmt.Sprintf("内置转换（%d 协程），共 %d 个旧版 Excel…", workers, len(paths)),
	})
	for result := range results {
		if result.err != nil {
			if firstErr == nil {
				firstErr = result.err
				cancel()
			}
			continue
		}
		if firstErr != nil {
			continue
		}
		completed += result.n
		s.broker.Notify(sse.ProgressUpdate{
			Step:      "converting",
			Total:     len(paths),
			Processed: completed,
			Message:   fmt.Sprintf("内置转换（%d 协程）：已完成 %d / %d 个文件，耗时 %.1f 秒", workers, completed, len(paths), time.Since(started).Seconds()),
		})
	}
	log.Printf("转换阶段：workers=%d files=%d elapsed=%.3fs", workers, len(paths), time.Since(started).Seconds())
	if firstErr != nil {
		return firstErr
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if completed != len(paths) {
		return errors.New("旧版 Excel 转换未全部完成，原文件已保留")
	}
	return nil
}

func (s *FileService) convertGoBatch(ctx context.Context, paths []string) error {
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ConvertedFile(path) != "" {
			continue
		}
		book, err := xlsimport.ReadFile(ctx, path)
		if err != nil {
			return goConversionError(path, err)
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
			return goConversionError(path, err)
		}
		if err = ctx.Err(); err != nil {
			os.Remove(final)
			return err
		}
		if err = os.WriteFile(path+".converted", []byte(filepath.Base(final)), 0644); err != nil {
			os.Remove(final)
			return err
		}
	}
	return nil
}

func goConversionError(path string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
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
