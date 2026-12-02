package service

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xuri/excelize/v2"

	"searchExcel/internal/sse"
)

type IndexerService struct {
	searcher *SearcherService
	broker   *sse.Broker
	ctx      context.Context
}

func NewIndexerService(ss *SearcherService, broker ...*sse.Broker) *IndexerService {
	b := sse.GetBroker()
	if len(broker) > 0 && broker[0] != nil {
		b = broker[0]
	}
	return &IndexerService{searcher: ss, broker: b, ctx: context.Background()}
}

func (s *IndexerService) SetContext(ctx context.Context) {
	s.ctx = ctx
}

// IndexDirectory 并发流式读取目录下的 .xlsx 文件并在单个数据库事务中写入索引。
func (s *IndexerService) IndexDirectory(dir string, rebuild bool) error {
	dir = canonicalIndexPath(dir)
	var paths []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "__MACOSX" || strings.HasPrefix(d.Name(), ".")) && path != dir {
			return filepath.SkipDir
		}
		if !d.IsDir() && !strings.HasPrefix(d.Name(), "~$") && !strings.HasPrefix(d.Name(), "._") && strings.EqualFold(filepath.Ext(path), ".xlsx") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("无法读取文件目录，请检查目录权限：%w", err)
	}
	if len(paths) == 0 && !rebuild {
		return fmt.Errorf("没有找到可读取的 Excel 文件，请上传包含 Excel 的 ZIP")
	}

	started := time.Now()
	tx, err := s.searcher.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if rebuild {
		if _, err = tx.Exec(clearSQL); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	workers := min(workerCount("INDEX_WORKERS", 4, 8), max(1, len(paths)))
	jobs := make(chan string)
	batches := make(chan indexBatch, workers*2)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			emit := func(batch indexBatch) error {
				select {
				case batches <- batch:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			for path := range jobs {
				if ctx.Err() != nil {
					return
				}
				f, openErr := excelize.OpenFile(path, excelize.Options{UnzipXMLSizeLimit: 8 << 20, UnzipSizeLimit: MaxExpandedBytes})
				if openErr != nil {
					_ = emit(indexBatch{path: path, err: fmt.Errorf("无法读取「%s」，请确认文件没有损坏或设置密码；已有索引保持不变", filepath.Base(path))})
					return
				}
				_, readErr := readWorkbook(ctx, path, f, emit)
				_ = f.Close()
				if err := emit(indexBatch{path: path, done: true, err: readErr}); err != nil {
					return
				}
				if readErr != nil {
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
	go func() { wg.Wait(); close(batches) }()

	writer := newIndexWriter(tx)
	defer writer.close()
	totalRows, completed := 0, 0
	var firstErr error
	lastProgress := time.Time{}
	for batch := range batches {
		if firstErr != nil {
			continue
		}
		if batch.err != nil {
			firstErr = batch.err
			cancel()
			continue
		}
		if err = writer.write(batch); err != nil {
			firstErr = err
			cancel()
			continue
		}
		totalRows += len(batch.rows)
		if batch.done {
			completed++
		}
		if batch.done || time.Since(lastProgress) >= 400*time.Millisecond {
			s.broker.Notify(sse.ProgressUpdate{
				Step:      "indexing",
				Filename:  filepath.Base(batch.path),
				Processed: completed,
				Total:     len(paths),
				Message:   fmt.Sprintf("并行整理（%d 协程）：已完成 %d / %d 个文件，已整理 %d 行，耗时 %.1f 秒", workers, completed, len(paths), totalRows, time.Since(started).Seconds()),
			})
			lastProgress = time.Now()
		}
	}
	if firstErr != nil {
		return firstErr
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("保存搜索数据失败：%w", err)
	}
	elapsed := time.Since(started).Seconds()
	log.Printf("索引完成：workers=%d files=%d rows=%d elapsed=%.3fs", workers, len(paths), totalRows, elapsed)
	s.broker.Notify(sse.ProgressUpdate{
		Step:      "finished",
		Processed: len(paths),
		Total:     len(paths),
		Message:   fmt.Sprintf("处理完成：%d 个文件、%d 行数据，索引用时 %.1f 秒，现在可以搜索了", len(paths), totalRows, elapsed),
	})
	return nil
}
