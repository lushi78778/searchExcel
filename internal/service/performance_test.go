package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func benchmarkWorkbook(tb testing.TB, rows, columns int) *excelize.File {
	tb.Helper()
	f := excelize.NewFile()
	tb.Cleanup(func() { f.Close() })
	header := make([]string, columns)
	for c := range header {
		header[c] = fmt.Sprintf("column-%d", c)
	}
	f.SetSheetRow("Sheet1", "A1", &header)
	for r := 0; r < rows; r++ {
		row := make([]string, columns)
		for c := range row {
			row[c] = fmt.Sprintf("value-%06d-%02d", r, c)
		}
		if err := f.SetSheetRow("Sheet1", fmt.Sprintf("A%d", r+2), &row); err != nil {
			tb.Fatal(err)
		}
	}
	return f
}
func benchmarkDB(tb testing.TB) (*SearcherService, string) {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "index.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		tb.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	tb.Cleanup(func() { db.Close() })
	if err = initializeSchema(db); err != nil {
		tb.Fatal(err)
	}
	return &SearcherService{db: db}, path
}

// 保留优化前的写入方式，作为可重复运行的性能对照。
func legacyIndex(tx *sql.Tx, path string, f *excelize.File) error {
	if _, err := tx.Exec("DELETE FROM records WHERE file_path=?", path); err != nil {
		return err
	}
	stmt, err := tx.Prepare("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES(?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, sheet := range f.GetSheetList() {
		rows, err := f.GetRows(sheet)
		if err != nil {
			return err
		}
		if len(rows) < 2 {
			continue
		}
		header, _ := json.Marshal(rows[0])
		for _, row := range rows[1:] {
			data, _ := json.Marshal(row)
			seen := map[string]bool{}
			for _, cell := range row {
				key := strings.TrimSpace(cell)
				if key != "" && !seen[key] {
					seen[key] = true
					if _, err = stmt.Exec(key, path, sheet, header, data); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}
func BenchmarkIndexStorage(b *testing.B) {
	f := benchmarkWorkbook(b, 10000, 12)
	for _, layout := range []string{"legacy", "normalized"} {
		b.Run(layout, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				ss, path := benchmarkDB(b)
				tx, err := ss.db.Begin()
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				if layout == "legacy" {
					err = legacyIndex(tx, "fixture.xlsx", f)
				} else {
					_, err = ss.IndexExcelFile(tx, "fixture.xlsx", f)
				}
				if err != nil {
					tx.Rollback()
					b.Fatal(err)
				}
				if err = tx.Commit(); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				info, _ := os.Stat(path)
				b.ReportMetric(float64(info.Size()), "db-bytes")
				ss.db.Close()
				b.StartTimer()
			}
		})
	}
}
func BenchmarkIndexPipeline(b *testing.B) {
	root := b.TempDir()
	f := benchmarkWorkbook(b, 1500, 12)
	for i := 0; i < 8; i++ {
		if err := f.SaveAs(filepath.Join(root, fmt.Sprintf("fixture-%d.xlsx", i))); err != nil {
			b.Fatal(err)
		}
	}
	for _, workers := range []string{"1", "4"} {
		b.Run("workers-"+workers, func(b *testing.B) {
			b.Setenv("INDEX_WORKERS", workers)
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				ss, _ := benchmarkDB(b)
				is := NewIndexerService(ss)
				b.StartTimer()
				if err := is.processAndIndexDirectory(root, false); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				ss.db.Close()
				b.StartTimer()
			}
		})
	}
}
func TestMixedLegacyAndNormalizedSearch(t *testing.T) {
	ss := testSearcher(t)
	_, err := ss.db.Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('张三','legacy.xlsx','Sheet1','[\"姓名\"]','[\"张三\"]')")
	if err != nil {
		t.Fatal(err)
	}
	f := excelize.NewFile()
	defer f.Close()
	f.SetSheetRow("Sheet1", "A1", &[]string{"姓名"})
	f.SetSheetRow("Sheet1", "A2", &[]string{"张三"})
	tx, _ := ss.db.Begin()
	if _, err = ss.IndexExcelFile(tx, "new.xlsx", f); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	_, hits, err := ss.SearchByID("张三")
	if err != nil || hits != 2 {
		t.Fatalf("compatibility: %d %v", hits, err)
	}
	tx, _ = ss.db.Begin()
	if _, err = ss.IndexExcelFile(tx, "legacy.xlsx", f); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	_, hits, err = ss.SearchByID("张三")
	if err != nil || hits != 2 {
		t.Fatalf("replacement: %d %v", hits, err)
	}
	var old int
	ss.db.QueryRow("SELECT COUNT(*) FROM records").Scan(&old)
	if old != 0 {
		t.Fatal("legacy file not replaced")
	}
}
func TestConcurrentPipelineMatchesSerial(t *testing.T) {
	root := t.TempDir()
	f := benchmarkWorkbook(t, 200, 5)
	for i := 0; i < 8; i++ {
		f.SaveAs(filepath.Join(root, fmt.Sprintf("file-%d.xlsx", i)))
	}
	ss := testSearcher(t)
	t.Setenv("INDEX_WORKERS", "4")
	is := NewIndexerService(ss)
	if err := is.processAndIndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	var rows, keys int
	ss.db.QueryRow("SELECT COUNT(*) FROM excel_rows").Scan(&rows)
	ss.db.QueryRow("SELECT COUNT(*) FROM cell_keys").Scan(&keys)
	if rows != 1600 || keys != 8000 {
		t.Fatalf("missing data: rows=%d keys=%d", rows, keys)
	}
	t.Setenv("INDEX_WORKERS", "1")
	if err := is.processAndIndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	_, hits, err := ss.SearchByID("value-000001-01")
	if err != nil || hits != 8 {
		t.Fatalf("serial mismatch: %d %v", hits, err)
	}
}

func TestCanceledPipelineRollsBack(t *testing.T) {
	ss := testSearcher(t)
	ss.db.Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('keep','old','Sheet1','[]','[]')")
	root := t.TempDir()
	f := benchmarkWorkbook(t, 10, 5)
	f.SaveAs(filepath.Join(root, "valid.xlsx"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	is := NewIndexerService(ss)
	is.SetContext(ctx)
	if err := is.processAndIndexDirectory(root, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	_, hits, err := ss.SearchByID("keep")
	if err != nil || hits != 1 {
		t.Fatal("old index not preserved")
	}
	var n int
	ss.db.QueryRow("SELECT COUNT(*) FROM excel_rows").Scan(&n)
	if n != 0 {
		t.Fatal("partial transaction committed")
	}
}
