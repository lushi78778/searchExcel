package service

import (
	"context"
	"database/sql"
	"errors"
	"os"
)

type fileStamp struct {
	size, mtimeNS int64
}

type indexedFile struct {
	stamp fileStamp
	rows  int
}

type indexPlan struct {
	pending    []string
	stamps     map[string]fileStamp
	unreadable map[string]error
	unchanged  map[string]int
}

func inspectIndexSource(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	if !info.Mode().IsRegular() {
		return fileStamp{}, &inputFileError{cause: errors.New("来源路径不是普通文件")}
	}
	return fileStamp{size: info.Size(), mtimeNS: info.ModTime().UnixNano()}, nil
}

func loadIndexedFiles(tx *sql.Tx) (map[string]indexedFile, error) {
	rows, err := tx.Query(`SELECT file_path,size,mtime_ns,row_count FROM excel_indexed_files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := map[string]indexedFile{}
	for rows.Next() {
		var path string
		var file indexedFile
		if err := rows.Scan(&path, &file.stamp.size, &file.stamp.mtimeNS, &file.rows); err != nil {
			return nil, err
		}
		files[path] = file
	}
	return files, rows.Err()
}

func planIndexFiles(ctx context.Context, tx *sql.Tx, paths []string, reuseIndex bool) (indexPlan, error) {
	plan := indexPlan{
		stamps: make(map[string]fileStamp, len(paths)), unreadable: map[string]error{}, unchanged: map[string]int{},
	}
	var previous map[string]indexedFile
	if reuseIndex {
		var err error
		previous, err = loadIndexedFiles(tx)
		if err != nil {
			return plan, err
		}
	}
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		stamp, err := inspectIndexSource(path)
		if err != nil {
			if !skipFileError(err) {
				return plan, err
			}
			plan.unreadable[path] = err
		} else {
			plan.stamps[path] = stamp
			if len(previous) > 0 {
				if old, ok := previous[storeIndexPath(path)]; ok && old.stamp == stamp {
					plan.unchanged[path] = old.rows
					continue
				}
			}
		}
		plan.pending = append(plan.pending, path)
	}
	return plan, nil
}
