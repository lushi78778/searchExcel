package service_test

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/service"
)

func TestBatchContainsMatchesIndividualQueries(t *testing.T) {
	ss := testSearcher(t)
	book := excelize.NewFile()
	defer book.Close()
	for row := 1; row <= 225; row++ {
		cells := []string{"AaAa", "上海上海", "标点 %_.*", "Éclair", fmt.Sprintf("单独-%d", row)}
		if err := book.SetSheetRow("Sheet1", fmt.Sprintf("A%d", row), &cells); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	tx, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := ss.IndexExcelFile(tx, filepath.Join(root, "B.xlsx"), book); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES(?,?,'Legacy','[]','["old"]')`, "AaAa", filepath.Join(root, "A.xlsx")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	terms := []string{"A", "aa", "AaA", "上海", "海上", "%_", ".*", "É", "é", "单独-225", "偶然", "AaAa", "100%"}
	for _, ignoreCase := range []bool{false, true} {
		opts := service.SearchOptions{IgnoreCase: ignoreCase, Contains: true}
		grouped, count, err := ss.SearchWithOptions(context.Background(), strings.Join(terms, "\n"), opts)
		if err != nil {
			t.Fatal(err)
		}
		var individualTotal uint64
		for _, term := range terms {
			single, hits, err := ss.SearchWithOptions(context.Background(), term, opts)
			if err != nil || !reflect.DeepEqual(grouped[term], single[term]) {
				t.Fatalf("词 %q 忽略大小写=%t：批量 %d 行，单词 %d 行，错误 %v", term, ignoreCase, len(grouped[term]), hits, err)
			}
			individualTotal += hits
		}
		if count != individualTotal {
			t.Fatalf("批量命中数 %d，单词累计 %d", count, individualTotal)
		}
	}
}

func TestIgnoreCaseExactSearchUsesExpressionIndexes(t *testing.T) {
	ss := testSearcher(t)
	for sql, index := range map[string]string{
		"SELECT row_id FROM cell_keys WHERE LOWER(value)=LOWER(?)":   "idx_cell_keys_lower",
		"SELECT id FROM records WHERE LOWER(identity_code)=LOWER(?)": "idx_records_identity_lower",
	} {
		var id, parent, unused int
		var detail string
		if err := ss.GetDB().QueryRow("EXPLAIN QUERY PLAN "+sql, "Keyword").Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(detail, "SEARCH ") || !strings.Contains(detail, index) {
			t.Fatalf("未使用 %s：%s", index, detail)
		}
	}
}
