package service_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/service"
)

func TestLegacyPathAliasesAreOneSearchResult(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	old := *config.Conf
	t.Cleanup(func() { *config.Conf = old })
	config.Conf.Paths.FilesPath = filepath.Join(root, "files")
	if err := os.MkdirAll(filepath.Join(root, "files", "batch"), 0755); err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(root, "files", "batch", "table.xlsx")
	if err := os.WriteFile(abs, []byte("synthetic"), 0644); err != nil {
		t.Fatal(err)
	}
	ss := testSearcher(t)
	for _, path := range []string{filepath.Join("files", "batch", "table.xlsx"), abs} {
		if _, err := ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES(?,?,?,?,?)`, "ID-1", path, "S", `["编号"]`, `["ID-1"]`); err != nil {
			t.Fatal(err)
		}
	}
	results, hits, err := ss.SearchByID("ID-1")
	if err != nil || hits != 1 {
		t.Fatalf("同一文件路径别名重复：%d %v", hits, err)
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatal(err)
	}
	if results["ID-1"][0].FilePath != canonical {
		t.Fatal("结果路径未规范化")
	}
}

func TestReindexReplacesLegacyRelativePath(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	ss := testSearcher(t)
	if _, err := ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('OLD','table.xlsx','S','["编号"]','["OLD"]')`); err != nil {
		t.Fatal(err)
	}
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetCellStr("Sheet1", "A1", "编号")
	_ = f.SetCellStr("Sheet1", "A2", "NEW")
	tx, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = ss.IndexExcelFile(tx, filepath.Join(root, "table.xlsx"), f); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, n, err := ss.SearchByID("OLD"); err != nil || n != 0 {
		t.Fatalf("旧相对路径残留：%d %v", n, err)
	}
	if _, n, err := ss.SearchByID("NEW"); err != nil || n != 1 {
		t.Fatalf("新结果异常：%d %v", n, err)
	}
}

func TestLegacyPathAliasesAfterReopening(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	dbpath := filepath.Join(root, "index.db")
	ss, err := service.OpenSearcher(dbpath)
	if err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(root, "table.xlsx")
	for i, path := range []string{"table.xlsx", abs} {
		res, err := ss.GetDB().Exec(`INSERT INTO excel_sheets(file_path,sheet_name,header_json) VALUES(?,'S','["编号"]')`, path)
		if err != nil {
			t.Fatal(err)
		}
		sid, _ := res.LastInsertId()
		res, err = ss.GetDB().Exec(`INSERT INTO excel_rows(sheet_id,row_number,data_json) VALUES(?,2,?)`, sid, `["ID-1"]`)
		if err != nil {
			t.Fatal(err)
		}
		rid, _ := res.LastInsertId()
		if _, err = ss.GetDB().Exec(`INSERT INTO cell_keys(value,row_id) VALUES('ID-1',?)`, rid); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			_, err = ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('ID-1','table.xlsx','S','["编号"]','["ID-1"]')`)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	ss.Close()
	ss, err = service.OpenSearcher(dbpath)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	if _, n, err := ss.SearchByID("ID-1"); err != nil || n != 1 {
		t.Fatalf("升级后重复：%d %v", n, err)
	}
	var sheets, rows, keys int
	ss.GetDB().QueryRow("SELECT COUNT(*) FROM excel_sheets").Scan(&sheets)
	ss.GetDB().QueryRow("SELECT COUNT(*) FROM excel_rows").Scan(&rows)
	ss.GetDB().QueryRow("SELECT COUNT(*) FROM cell_keys").Scan(&keys)
	if sheets != 2 || rows != 2 || keys != 2 {
		t.Fatalf("启动不应删除原有索引：%d %d %d", sheets, rows, keys)
	}
}

func TestDifferentImportBatchesKeepSeparateSources(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	ss := testSearcher(t)
	for _, batch := range []string{"导入-样本-123", "导入-样本-456"} {
		_, err := ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('ID-1',?,'S','["编号"]','["ID-1"]')`, filepath.Join("files", batch, "table.xlsx"))
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, n, err := ss.SearchByID("ID-1"); err != nil || n != 2 {
		t.Fatalf("两个真实来源被错误合并：%d %v", n, err)
	}
}

func TestReindexRollbackPreservesLegacyAlias(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	ss := testSearcher(t)
	if _, err := ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('OLD','table.xlsx','S','[]','["OLD"]')`); err != nil {
		t.Fatal(err)
	}
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetCellStr("Sheet1", "A1", "编号")
	_ = f.SetCellStr("Sheet1", "A2", "NEW")
	tx, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = ss.IndexExcelFile(tx, filepath.Join(root, "table.xlsx"), f); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, n, err := ss.SearchByID("OLD"); err != nil || n != 1 {
		t.Fatalf("回滚丢失旧索引：%d %v", n, err)
	}
	if _, n, err := ss.SearchByID("NEW"); err != nil || n != 0 {
		t.Fatalf("未提交的新索引泄漏：%d %v", n, err)
	}
}

func TestSymlinkPathAliasesAreOneSource(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "table.xlsx")
	alias := filepath.Join(root, "alias.xlsx")
	if err := os.WriteFile(file, []byte("synthetic"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, alias); err != nil {
		t.Skipf("环境不支持符号链接：%v", err)
	}
	ss := testSearcher(t)
	for _, path := range []string{file, alias} {
		if _, err := ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('ID-1',?,'S','[]','["ID-1"]')`, path); err != nil {
			t.Fatal(err)
		}
	}
	if _, hits, err := ss.SearchByID("ID-1"); err != nil || hits != 1 {
		t.Fatalf("符号链接产生重复来源：%d %v", hits, err)
	}
}
