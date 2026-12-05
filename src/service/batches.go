package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lushi78778/searchExcel/src/config"
)

var (
	ErrInvalidBatch  = errors.New("批次名称无效")
	ErrBatchNotFound = errors.New("未找到指定的导入批次")
)

const BatchDeleteStagingDirectory = ".search-excel-delete-batch"

type BatchSummary struct {
	Name      string `json:"name"`
	Files     int    `json:"files"`
	Rows      int    `json:"rows"`
	UpdatedAt string `json:"updated_at"`
}

// ListBatches 列出资料目录下的顶层导入批次，并统计其已索引的文件数与数据行数。
func (s *SearcherService) ListBatches() ([]BatchSummary, error) {
	root := canonicalIndexPath(config.Conf.Paths.FilesPath)
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []BatchSummary{}, nil
		}
		return nil, err
	}

	type batchMeta struct {
		summary BatchSummary
		modTime time.Time
	}
	byName := map[string]*batchMeta{}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		byName[name] = &batchMeta{
			summary: BatchSummary{
				Name:      name,
				UpdatedAt: info.ModTime().Format("2006-01-02 15:04"),
			},
			modTime: info.ModTime(),
		}
	}
	if len(byName) == 0 {
		return []BatchSummary{}, nil
	}

	// 从 excel_indexed_files 聚合各批次的文件数和行数；旧库未建元数据时回退统计 excel_sheets。
	rows, err := s.db.Query(`SELECT file_path, row_count FROM excel_indexed_files`)
	if err != nil {
		return nil, err
	}
	countedPaths := map[string]bool{}
	for rows.Next() {
		var stored string
		var count int
		if err := rows.Scan(&stored, &count); err != nil {
			rows.Close()
			return nil, err
		}
		resolved := resolveIndexPath(stored)
		countedPaths[resolved] = true
		if batch := topBatchName(root, resolved); batch != "" {
			if item := byName[batch]; item != nil {
				item.summary.Files++
				item.summary.Rows += count
			}
		}
	}
	rowErr := rows.Err()
	rows.Close()
	if rowErr != nil {
		return nil, rowErr
	}

	legacyRows, err := s.db.Query(`SELECT s.file_path, COUNT(r.id) FROM excel_sheets s LEFT JOIN excel_rows r ON r.sheet_id=s.id GROUP BY s.file_path`)
	if err == nil {
		for legacyRows.Next() {
			var stored string
			var count int
			if scanErr := legacyRows.Scan(&stored, &count); scanErr != nil {
				break
			}
			resolved := resolveIndexPath(stored)
			if countedPaths[resolved] {
				continue
			}
			countedPaths[resolved] = true
			if batch := topBatchName(root, resolved); batch != "" {
				if item := byName[batch]; item != nil {
					item.summary.Files++
					item.summary.Rows += count
				}
			}
		}
		legacyRows.Close()
	}

	list := make([]*batchMeta, 0, len(byName))
	for _, item := range byName {
		list = append(list, item)
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].modTime.Equal(list[j].modTime) {
			return list[i].modTime.After(list[j].modTime)
		}
		return list[i].summary.Name < list[j].summary.Name
	})

	result := make([]BatchSummary, len(list))
	for i, item := range list {
		result[i] = item.summary
	}
	return result, nil
}

// DeleteBatch 暂存一个批次，并随索引删除提交恢复标记。
func (s *SearcherService) DeleteBatch(name string) (err error) {
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name || !filepath.IsLocal(name) {
		return ErrInvalidBatch
	}
	if err := s.RecoverPendingBatchDelete(); err != nil {
		return err
	}
	root := canonicalIndexPath(config.Conf.Paths.FilesPath)
	tx, err := s.beginLibraryTransaction()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	target := filepath.Join(root, name)
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrBatchNotFound
		}
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidBatch
	}
	canonicalTarget := canonicalIndexPath(target)

	var dbPath string
	if err := tx.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&dbPath); err != nil {
		return err
	}
	if dbPath != "" {
		relative, relErr := filepath.Rel(canonicalTarget, canonicalIndexPath(dbPath))
		if relErr == nil && filepath.IsLocal(relative) {
			return errors.New("数据库位于该批次目录内，无法删除")
		}
	}

	stored, err := storedPaths(tx)
	if err != nil {
		return err
	}
	for _, path := range stored {
		resolved := resolveIndexPath(path)
		rel, relErr := filepath.Rel(canonicalTarget, resolved)
		if relErr == nil && (rel == "." || (filepath.IsLocal(rel) && rel != "..")) {
			if err := deleteIndexedPath(tx, path); err != nil {
				return err
			}
		}
	}

	stage := filepath.Join(root, BatchDeleteStagingDirectory)
	if err := os.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback()
		err = errors.Join(err, s.RecoverPendingBatchDelete())
	}()
	if err := os.Rename(target, filepath.Join(stage, name)); err != nil {
		return fmt.Errorf("无法移除批次目录：%w", err)
	}
	if _, err := tx.Exec("INSERT INTO pending_batch_delete VALUES (1)"); err != nil {
		return err
	}
	return tx.Commit()
}

// RecoverPendingBatchDelete 在启动和删除时恢复未提交的批次或清理已提交的暂存目录。
func (s *SearcherService) RecoverPendingBatchDelete() error {
	tx, err := s.beginLibraryTransaction()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	root := config.Conf.Paths.FilesPath
	stage := filepath.Join(root, BatchDeleteStagingDirectory)
	info, err := os.Lstat(stage)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("批次删除暂存路径不是普通目录：%s", stage)
	}
	var committed bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pending_batch_delete)").Scan(&committed); err != nil {
		return err
	}
	if !committed {
		if info == nil {
			return nil
		}
		return restoreStagedFiles(root, stage)
	}
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM pending_batch_delete"); err != nil {
		return err
	}
	return tx.Commit()
}

func topBatchName(canonicalRoot, resolvedPath string) string {
	rel, err := filepath.Rel(canonicalRoot, resolvedPath)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return ""
	}
	slash := filepath.ToSlash(rel)
	first, _, hasSep := strings.Cut(slash, "/")
	if !hasSep || strings.HasPrefix(first, ".") {
		return ""
	}
	return first
}
