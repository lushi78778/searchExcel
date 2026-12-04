package service

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"

	"github.com/lushi78778/searchExcel/src/config"
)

// Indexed paths relative to the library are marked to distinguish them from legacy paths relative to the working directory.
const libraryPathPrefix = "files:/"

func storeIndexPath(path string) string {
	if config.Conf.Paths.FilesPath != "" {
		relative, err := filepath.Rel(canonicalIndexPath(config.Conf.Paths.FilesPath), path)
		if err == nil && relative != "." && filepath.IsLocal(relative) {
			return libraryPathPrefix + filepath.ToSlash(relative)
		}
	}
	return path
}

func resolveIndexPath(path string) string {
	if relative, marked := strings.CutPrefix(path, libraryPathPrefix); marked {
		relative = filepath.FromSlash(relative)
		if config.Conf.Paths.FilesPath == "" || !filepath.IsLocal(relative) {
			return path
		}
		path = filepath.Join(config.Conf.Paths.FilesPath, relative)
	}
	return canonicalIndexPath(path)
}

// canonicalIndexPath 统一新旧索引路径，仅检查路径元数据，不读取表格内容。
func canonicalIndexPath(path string) string {
	if path == "" {
		return path
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if _, err = os.Stat(absolute); err != nil && !filepath.IsAbs(path) && filepath.IsLocal(path) && config.Conf.Paths.FilesPath != "" {
		candidate, absErr := filepath.Abs(filepath.Join(config.Conf.Paths.FilesPath, path))
		if absErr == nil {
			if _, err = os.Stat(candidate); err == nil {
				absolute = candidate
			}
		}
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	return filepath.Clean(absolute)
}

// storedPaths 只读取索引中的来源路径，供重新索引时替换同一文件的历史别名。
func storedPaths(tx *sql.Tx) ([]string, error) {
	rows, err := tx.Query(`SELECT file_path FROM records WHERE file_path IS NOT NULL AND file_path<>''
 UNION SELECT file_path FROM excel_sheets UNION SELECT file_path FROM excel_indexed_files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err = rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

func deleteIndexedPath(tx *sql.Tx, path string) error {
	for _, query := range []string{
		"DELETE FROM records WHERE file_path=?",
		"DELETE FROM cell_keys WHERE row_id IN (SELECT r.id FROM excel_rows r JOIN excel_sheets s ON s.id=r.sheet_id WHERE s.file_path=?)",
		"DELETE FROM excel_rows WHERE sheet_id IN (SELECT id FROM excel_sheets WHERE file_path=?)",
		"DELETE FROM excel_sheets WHERE file_path=?",
		"DELETE FROM excel_indexed_files WHERE file_path=?",
	} {
		if _, err := tx.Exec(query, path); err != nil {
			return err
		}
	}
	return nil
}
