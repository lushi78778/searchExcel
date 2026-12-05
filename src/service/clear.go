package service

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lushi78778/searchExcel/src/config"
)

const (
	ClearStagingDirectory = ".search-excel-clear"
	WriteProbePrefix      = ".权限检查-"
)

// ClearLibrary 先暂存表格，待数据库提交后再删除。临时目录与原件位于同一个文件系统。
func (s *SearcherService) ClearLibrary() (err error) {
	if err := s.RecoverPendingClear(); err != nil {
		return err
	}
	root := config.Conf.Paths.FilesPath
	tx, err := s.beginLibraryTransaction()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	committed, err := clearWasCommitted(tx)
	if err != nil {
		return err
	}
	if committed {
		return errors.New("已有清空操作等待完成，请稍后重试")
	}
	var dbPath string
	if err := tx.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&dbPath); err != nil {
		return err
	}
	if dbPath != "" {
		relative, err := filepath.Rel(canonicalIndexPath(root), canonicalIndexPath(dbPath))
		if err == nil && filepath.IsLocal(relative) {
			return errors.New("数据库位于资料目录内，无法安全清空")
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	stage := filepath.Join(root, ClearStagingDirectory)
	if err := os.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback()
		err = errors.Join(err, s.RecoverPendingClear())
	}()
	for _, entry := range entries {
		name := entry.Name()
		if name == ".keep" || name == ".DS_Store" || strings.HasPrefix(name, WriteProbePrefix) {
			continue
		}
		if err := os.Rename(filepath.Join(root, name), filepath.Join(stage, name)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(clearSQL); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM pending_batch_delete; INSERT INTO pending_clear VALUES (1)"); err != nil {
		return err
	}
	return tx.Commit()
}

// RecoverPendingClear 以数据库事务的提交标记决定恢复原件或完成删除。
func (s *SearcherService) RecoverPendingClear() error {
	tx, err := s.beginLibraryTransaction()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	root := config.Conf.Paths.FilesPath
	stage := filepath.Join(root, ClearStagingDirectory)
	info, err := os.Lstat(stage)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && !info.IsDir() {
		return fmt.Errorf("清空暂存路径不是目录：%s", stage)
	}
	committed, err := clearWasCommitted(tx)
	if err != nil {
		return err
	}
	if committed {
		if err := os.RemoveAll(stage); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM pending_clear"); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return s.compactIndex()
	}
	if info == nil {
		return nil
	}
	return restoreStagedFiles(root, stage)
}

func (s *SearcherService) beginLibraryTransaction() (*sql.Tx, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	// 在移动或恢复文件前取得 SQLite 写锁，避免共用数据库的进程互相干扰。
	if _, err := tx.Exec("UPDATE pending_clear SET committed = committed"); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func clearWasCommitted(tx *sql.Tx) (bool, error) {
	var committed bool
	err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pending_clear)").Scan(&committed)
	return committed, err
}

func restoreStagedFiles(root, stage string) error {
	entries, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	var restoreErr error
	for _, entry := range entries {
		target := filepath.Join(root, entry.Name())
		_, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			err = os.Rename(filepath.Join(stage, entry.Name()), target)
		} else if err == nil {
			err = fmt.Errorf("恢复暂存文件时发现同名路径：%s", target)
		}
		restoreErr = errors.Join(restoreErr, err)
	}
	if restoreErr != nil {
		return restoreErr
	}
	return os.Remove(stage)
}
