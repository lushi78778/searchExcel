package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/sse"
	"github.com/lushi78778/searchExcel/src/xlsimport"
)

type IndexerService struct {
	searcher *SearcherService
	broker   *sse.Broker
	ctx      context.Context
	worker   fileWorker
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

// IndexDirectory 并发读取目录下的 XLS 和 XLSX 文件并在单个数据库事务中写入索引。
func (s *IndexerService) IndexDirectory(dir string, rebuild bool) error {
	return s.indexDirectory(dir, rebuild, false, nil, 0, s.worker)
}

func indexableWorkbook(path string) bool {
	ext := filepath.Ext(path)
	return strings.EqualFold(ext, ".xlsx") || strings.EqualFold(ext, ".xls")
}

func (s *IndexerService) indexDirectory(dir string, rebuild, readAll bool, known []string, priorSkipped int, worker fileWorker) error {
	dir = canonicalIndexPath(dir)
	var paths []string
	seen := map[string]bool{}
	generated := map[string]bool{}
	add := func(path string) {
		if !indexableWorkbook(path) {
			return
		}
		path = canonicalIndexPath(path)
		if !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	for _, path := range known {
		add(path)
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path != dir && (d == nil || !d.IsDir()) && fileUnavailable(err) && indexableWorkbook(path) {
				add(path)
				return nil
			}
			return err
		}
		if d.IsDir() && (d.Name() == "__MACOSX" || strings.HasPrefix(d.Name(), ".")) && path != dir {
			return filepath.SkipDir
		}
		if !d.IsDir() && !strings.HasPrefix(d.Name(), "~$") && !strings.HasPrefix(d.Name(), "._") && !strings.HasPrefix(d.Name(), ".xls-import-") {
			if source, marked := strings.CutSuffix(path, ".converted"); marked && strings.EqualFold(filepath.Ext(source), ".xls") {
				if target := ConvertedFile(source); target != "" {
					generated[canonicalIndexPath(target)] = true
				}
			}
			add(path)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("无法读取文件目录，请检查目录权限：%w", err)
	}
	kept := paths[:0]
	for _, path := range paths {
		if !generated[path] {
			kept = append(kept, path)
		} else {
			delete(seen, path)
		}
	}
	paths = kept
	if len(paths) == 0 && !rebuild && priorSkipped == 0 {
		return fmt.Errorf("没有找到可读取的 Excel 文件，请上传包含 Excel 的 ZIP")
	}

	started := time.Now()
	tx, err := s.searcher.db.BeginTx(s.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	plan, err := planIndexFiles(s.ctx, tx, paths, rebuild && !readAll)
	if err != nil {
		return err
	}
	log.Printf("索引计划：待处理=%d 复用=%d", len(plan.pending), len(plan.unchanged))
	writer := newIndexWriter(tx)
	defer writer.close()
	fullRebuild := rebuild && len(plan.unchanged) == 0
	deferIndexBuild := fullRebuild
	if !deferIndexBuild && len(plan.unchanged) == 0 {
		var hasKeys bool
		if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM cell_keys)`).Scan(&hasKeys); err != nil {
			return err
		}
		deferIndexBuild = !hasKeys
	}
	if fullRebuild {
		if _, err = tx.Exec(clearSQL + " DROP INDEX IF EXISTS idx_cell_keys_row; DROP INDEX IF EXISTS idx_cell_keys_lower;"); err != nil {
			return err
		}
	} else if deferIndexBuild {
		if _, err = tx.Exec("DROP INDEX IF EXISTS idx_cell_keys_row; DROP INDEX IF EXISTS idx_cell_keys_lower;"); err != nil {
			return err
		}
	} else if rebuild {
		if err := writer.pruneMissingFiles(seen); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	workers := min(workerCount("INDEX_WORKERS", 16), max(1, len(plan.pending)))
	schedule := newResourceScheduler("INDEX_WORKERS", 4, 16)
	worker, stop := worker.reuse(ctx, workers)
	defer stop()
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
				readErr := plan.unreadable[path]
				if readErr == nil {
					if err := schedule.acquire(ctx); err != nil {
						return
					}
					readErr = readFile(ctx, worker, path, emit)
					schedule.release()
				}
				skipped := readErr != nil && skipFileError(readErr)
				if err := emit(indexBatch{path: path, done: true, skipped: skipped, err: readErr}); err != nil {
					return
				}
				if readErr != nil && !skipped {
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, path := range plan.pending {
			select {
			case jobs <- path:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(batches) }()

	totalRows, completed, skipped := 0, len(plan.unchanged), priorSkipped
	fileRows := map[string]int{}
	for path, rows := range plan.unchanged {
		fileRows[path] = rows
		totalRows += rows
	}
	skippedFiles := map[string]bool{}
	var firstErr error
	lastProgress := time.Time{}
	for batch := range batches {
		if firstErr != nil {
			continue
		}
		if batch.skipped {
			if err = writer.discardFile(batch.path); err != nil {
				firstErr = err
				cancel()
				continue
			}
			totalRows -= fileRows[batch.path]
			delete(fileRows, batch.path)
			skippedFiles[batch.path] = true
			skipped++
			completed++
			warnFileSkipped(s.broker, batch.path, batch.err)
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
		fileRows[batch.path] += len(batch.rows)
		if batch.done {
			completed++
		}
		if batch.done || time.Since(lastProgress) >= 400*time.Millisecond {
			s.broker.Notify(sse.ProgressUpdate{
				Step:      "indexing",
				Filename:  filepath.Base(batch.path),
				Processed: completed,
				Total:     len(paths),
				Message:   fmt.Sprintf("并行整理（最多 %d 个读取任务）：已检查 %d / %d 个文件，已整理 %d 行，跳过 %d 个，耗时 %.1f 秒", workers, completed, len(paths), totalRows, skipped, time.Since(started).Seconds()),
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
	// 提交前再次检查指纹，避免将读取期间发生变更的文件记为已索引。
	reused := len(plan.unchanged)
	for _, path := range paths {
		if skippedFiles[path] {
			continue
		}
		stamp, statErr := inspectIndexSource(path)
		if statErr == nil && stamp != plan.stamps[path] {
			statErr = &inputFileError{cause: errors.New("文件在整理期间发生变化，请重新整理")}
		}
		_, unchanged := plan.unchanged[path]
		if statErr != nil {
			if !skipFileError(statErr) {
				return statErr
			}
			if err = writer.discardFile(path); err != nil {
				return err
			}
			totalRows -= fileRows[path]
			if unchanged {
				reused--
			}
			skippedFiles[path] = true
			skipped++
			warnFileSkipped(s.broker, path, statErr)
			continue
		}
		if !unchanged {
			if err = writer.recordFile(path, stamp, fileRows[path]); err != nil {
				return err
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	successful := len(paths) - len(skippedFiles)
	if successful == 0 && skipped > 0 {
		// 没有任何文件成功时不提交清空或删除，避免空结果覆盖原有索引。
		if err = tx.Rollback(); err != nil {
			return err
		}
	} else {
		log.Printf("准备提交索引：文件=%d 跳过=%d 行=%d 重建二级索引=%t", successful, skipped, totalRows, deferIndexBuild)
		if deferIndexBuild {
			if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS idx_cell_keys_row ON cell_keys(row_id);
				CREATE INDEX IF NOT EXISTS idx_cell_keys_lower ON cell_keys(LOWER(value));`); err != nil {
				return fmt.Errorf("重建索引结构失败：%w", err)
			}
		}
		if err = tx.Commit(); err != nil {
			return fmt.Errorf("保存搜索数据失败：%w", err)
		}
		_, _ = s.searcher.db.Exec("PRAGMA wal_checkpoint(PASSIVE);")
	}
	elapsed := time.Since(started).Seconds()
	log.Printf("索引完成：workers_peak=%d workers_max=%d files=%d reused=%d skipped=%d rows=%d elapsed=%.3fs", schedule.peakWorkers(), workers, successful, reused, skipped, totalRows, elapsed)
	level := ""
	message := fmt.Sprintf("处理完成：%d 个文件、%d 行数据，索引用时 %.1f 秒，现在可以搜索了", successful, totalRows, elapsed)
	if skipped > 0 {
		level = "warning"
		message = fmt.Sprintf("处理完成：成功 %d 个文件、%d 行数据，跳过 %d 个文件，请查看处理记录", successful, totalRows, skipped)
		if successful == 0 {
			message += "；已有索引保持不变"
		}
	}
	if reused > 0 {
		message += fmt.Sprintf("；复用 %d 个未变更文件的索引", reused)
	}
	s.broker.Notify(sse.ProgressUpdate{
		Step:      "finished",
		Processed: len(paths),
		Total:     len(paths),
		Message:   message,
		Level:     level,
	})
	return nil
}

func readFile(ctx context.Context, worker fileWorker, path string, emit func(indexBatch) error) error {
	if worker.executable == "" {
		return readIndexFile(ctx, path, "", emit)
	}
	var work string
	if strings.EqualFold(filepath.Ext(path), ".xlsx") {
		var err error
		work, err = os.MkdirTemp("", "searchExcel-index-")
		if err != nil {
			return &workerSetupError{cause: fmt.Errorf("无法创建索引临时目录：%w", err)}
		}
		defer os.RemoveAll(work)
	}
	_, err := worker.run(ctx, workerRequest{Operation: "index", Source: path, Output: work}, func(frame workerFrame) error {
		return emit(indexBatch{path: path, sheet: frame.Sheet, header: frame.Header, rows: frame.Rows})
	})
	return err
}

func readIndexFile(ctx context.Context, path, tempDir string, emit func(indexBatch) error) error {
	if strings.EqualFold(filepath.Ext(path), ".xls") {
		return readXLSIndex(ctx, path, emit)
	}
	f, err := excelize.OpenFile(path, excelize.Options{UnzipXMLSizeLimit: 8 << 20, UnzipSizeLimit: MaxExpandedBytes, TmpDir: tempDir})
	if f != nil {
		defer f.Close()
	}
	if err != nil {
		return classifyInputError(err)
	}
	if err := validateWorksheetXML(ctx, path, f); err != nil {
		return classifyInputError(err)
	}
	_, err = readWorkbook(ctx, path, f, emit)
	return classifyInputError(err)
}

func readXLSIndex(ctx context.Context, path string, emit func(indexBatch) error) error {
	book, err := xlsimport.ReadFile(ctx, path)
	if err != nil {
		return classifyInputError(err)
	}
	var batches sheetBatches
	err = book.WalkRows(ctx, func(sheet string, rowNo int, row []string) error {
		if sheet != batches.batch.sheet {
			if err := batches.flush(); err != nil {
				return err
			}
			var header []string
			if rowNo == 1 {
				header = row
			}
			batches = newSheetBatches(path, sheet, header, emit)
		}
		if rowNo == 1 {
			return nil
		}
		return batches.add(rowNo, row)
	})
	if err != nil {
		return classifyInputError(err)
	}
	return batches.flush()
}
