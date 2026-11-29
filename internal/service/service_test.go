package service

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"searchExcel/internal/config"
	"searchExcel/internal/sse"
)

func archive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, data := range files {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func writeArchive(t *testing.T, root string, data []byte) string {
	t.Helper()
	path := filepath.Join(root, "input.zip")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestRecursiveZIP(t *testing.T) {
	root := t.TempDir()
	inner := archive(t, map[string][]byte{"深层/名单.XLSX": []byte("fixture"), "说明.txt": []byte("ignored")})
	outer := archive(t, map[string][]byte{"资料/子包.ZIP": inner, "资料/旧表.xls": []byte("fixture"), "__MACOSX/._表.xlsx": []byte("ignored")})
	if err := extractExcel(writeArchive(t, root, outer), root); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"资料/子包.ZIP.解压/深层/名单.XLSX", "资料/旧表.xls"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "资料/子包.ZIP")); !os.IsNotExist(err) {
		t.Fatal("nested ZIP should be removed after extraction")
	}
}
func TestInvalidArchives(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string][]byte
		want  string
	}{
		{"traversal", map[string][]byte{"../escape.xlsx": []byte("x")}, "不安全"},
		{"windows traversal", map[string][]byte{"..\\escape.xlsx": []byte("x")}, "不安全"},
		{"empty", map[string][]byte{"说明.txt": []byte("text")}, "没有 Excel"},
		{"corrupt nested", map[string][]byte{"坏包.zip": []byte("bad")}, "无法打开"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			err := extractExcel(writeArchive(t, root, archive(t, tc.files)), root)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}
func TestZIPDepthLimit(t *testing.T) {
	data := archive(t, map[string][]byte{"sheet.xlsx": []byte("x")})
	for i := 0; i < 10; i++ {
		data = archive(t, map[string][]byte{"nested.zip": data})
	}
	root := t.TempDir()
	if err := extractExcel(writeArchive(t, root, data), root); err == nil || !strings.Contains(err.Error(), "8 层") {
		t.Fatalf("unexpected %v", err)
	}
}
func testSearcher(t *testing.T) *SearcherService {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	_, err = db.Exec("CREATE TABLE records (id INTEGER PRIMARY KEY, identity_code TEXT NOT NULL, file_path TEXT, sheet_name TEXT, header_row_json TEXT, data_row_json TEXT)")
	if err != nil {
		t.Fatal(err)
	}
	if err = initializeSchema(db); err != nil {
		t.Fatal(err)
	}
	return &SearcherService{db: db}
}
func TestIndexShortValuesDedupAndReplacement(t *testing.T) {
	ss := testSearcher(t)
	f := excelize.NewFile()
	defer f.Close()
	f.SetSheetRow("Sheet1", "A1", &[]string{"姓名", "编号", "重复编号"})
	f.SetSheetRow("Sheet1", "A2", &[]string{"张三", "A+B", "A+B"})
	index := func() {
		tx, err := ss.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = ss.IndexExcelFile(tx, "fixture.xlsx", f); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	index()
	index()
	results, hits, err := ss.SearchByID(" 张三 \n张三\nA+B\n不存在")
	if err != nil {
		t.Fatal(err)
	}
	if hits != 2 || len(results["张三"]) != 1 || len(results["A+B"]) != 1 {
		t.Fatalf("unexpected hits: %d, %#v", hits, results)
	}
	var count int
	ss.db.QueryRow("SELECT COUNT(*) FROM cell_keys").Scan(&count)
	if count != 2 {
		t.Fatalf("duplicate records: %d", count)
	}
	f.SetSheetRow("Sheet1", "A2", &[]string{"李四", "B", "B"})
	index()
	r, _, _ := ss.SearchByID("张三\n李四\nB")
	if len(r["张三"]) != 0 || len(r["B"]) != 1 {
		t.Fatal("reindex did not replace old values")
	}
}
func TestFailedRebuildPreservesIndex(t *testing.T) {
	ss := testSearcher(t)
	ss.db.Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('原数据','old','Sheet1','[]','[]')")
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "损坏.xlsx"), []byte("bad"), 0644)
	is := NewIndexerService(ss)
	if err := is.processAndIndexDirectory(root, true); err == nil {
		t.Fatal("expected failure")
	}
	_, n, err := ss.SearchByID("原数据")
	if err != nil || n != 1 {
		t.Fatal("original index lost")
	}
}
func TestConversionWithoutOutputKeepsOriginal(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("shell fixture")
	}
	root := t.TempDir()
	original := filepath.Join(root, "旧表.xls")
	os.WriteFile(original, []byte("original"), 0644)
	fake := filepath.Join(t.TempDir(), "soffice")
	os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0755)
	old := config.Conf.Paths.LibreofficePath
	config.Conf.Paths.LibreofficePath = fake
	t.Cleanup(func() { config.Conf.Paths.LibreofficePath = old })
	fs := NewFileService(nil, sse.NewBroker())
	if err := fs.convertXlsInDir(root); err == nil {
		t.Fatal("missing output must fail")
	}
	if data, err := os.ReadFile(original); err != nil || string(data) != "original" {
		t.Fatal("original lost")
	}
}

func TestFormattedCellValue(t *testing.T) {
	ss := testSearcher(t)
	f := excelize.NewFile()
	defer f.Close()
	f.SetCellValue("Sheet1", "A1", "编号")
	f.SetCellValue("Sheet1", "A2", 12)
	format := "00000"
	style, err := f.NewStyle(&excelize.Style{CustomNumFmt: &format})
	if err != nil {
		t.Fatal(err)
	}
	f.SetCellStyle("Sheet1", "A2", "A2", style)
	tx, _ := ss.db.Begin()
	if _, err = ss.IndexExcelFile(tx, "formatted.xlsx", f); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	_, hits, err := ss.SearchByID("00012")
	if err != nil || hits != 1 {
		t.Fatalf("formatted identifier not searchable: %d %v", hits, err)
	}
}
func TestArchiveBudget(t *testing.T) {
	for _, b := range []*archiveBudget{{bytes: maxExpandedBytes}, {entries: 10000}} {
		root := t.TempDir()
		path := writeArchive(t, root, archive(t, map[string][]byte{"table.xlsx": []byte("x")}))
		if err := extractArchive(path, root, b, 0); err == nil {
			t.Fatal("archive budget bypassed")
		}
	}
}
func TestFailedImportIsolatedFromRebuild(t *testing.T) {
	ss := testSearcher(t)
	root := t.TempDir()
	bad := filepath.Join(root, "导入-坏包")
	os.MkdirAll(bad, 0755)
	os.WriteFile(filepath.Join(bad, "broken.xlsx"), []byte("bad"), 0644)
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = root
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	fs := NewFileService(NewIndexerService(ss), sse.NewBroker())
	fs.processDirectory(bad, false)
	if _, err := os.Stat(filepath.Join(root, ".failed", "导入-坏包", "broken.xlsx")); err != nil {
		t.Fatal(err)
	}
	if err := fs.indexer.processAndIndexDirectory(root, true); err != nil {
		t.Fatalf("failed import blocked rebuild: %v", err)
	}
}
