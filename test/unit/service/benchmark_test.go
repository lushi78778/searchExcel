package service_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/service"
)

func benchmarkWorkbook(tb testing.TB, rows, columns int) *excelize.File {
	tb.Helper()
	f := excelize.NewFile()
	tb.Cleanup(func() { _ = f.Close() })
	header := make([]string, columns)
	for c := range header {
		header[c] = fmt.Sprintf("column-%d", c)
	}
	_ = f.SetSheetRow("Sheet1", "A1", &header)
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

func benchmarkDB(tb testing.TB) (*service.SearcherService, string) {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "index.db")
	ss, err := service.OpenSearcher(path)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = ss.Close() })
	return ss, path
}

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
				tx, err := ss.GetDB().Begin()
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
					_ = tx.Rollback()
					b.Fatal(err)
				}
				if err = tx.Commit(); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				info, _ := os.Stat(path)
				b.ReportMetric(float64(info.Size()), "db-bytes")
				_ = ss.Close()
				b.StartTimer()
			}
		})
	}
}

func BenchmarkIndexPipeline(b *testing.B) {
	root := b.TempDir()
	f := benchmarkWorkbook(b, 1500, 12)
	for i := 0; i < 8; i++ {
		out, err := os.Create(filepath.Join(root, fmt.Sprintf("fixture-%d.xlsx", i)))
		if err != nil {
			b.Fatal(err)
		}
		if err = f.Write(out); err != nil {
			_ = out.Close()
			b.Fatal(err)
		}
		_ = out.Close()
	}
	for _, workers := range []string{"1", "4", "8", ""} {
		label := workers
		if label == "" {
			label = "auto"
		}
		b.Run("workers-"+label, func(b *testing.B) {
			b.Setenv("INDEX_WORKERS", workers)
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				ss, _ := benchmarkDB(b)
				is := service.NewIndexerService(ss)
				b.StartTimer()
				if err := is.IndexDirectory(root, false); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				_ = ss.Close()
				b.StartTimer()
			}
		})
	}
}
