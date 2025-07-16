// internal/service/searcher.go
package service

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"searchExcel/internal/config"
	"strings"

	"github.com/xuri/excelize/v2"
	_ "modernc.org/sqlite"
)

type SearchResult struct {
	FilePath  string
	SheetName string
	Header    []string
	DataRow   []string
}

type SearcherService struct {
	db *sql.DB
}

func NewSearcherService() *SearcherService {
	dbPath := config.Conf.Database.Path
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		log.Fatalf("Failed to open SQLite database: %v", err)
	}
	createTableSQL := `CREATE TABLE IF NOT EXISTS records (id INTEGER PRIMARY KEY, identity_code TEXT NOT NULL, file_path TEXT, sheet_name TEXT, header_row_json TEXT, data_row_json TEXT);`
	if _, err = db.Exec(createTableSQL); err != nil {
		log.Fatalf("Failed to create 'records' table: %v", err)
	}
	createIndexSQL := `CREATE INDEX IF NOT EXISTS idx_identity_code ON records (identity_code);`
	if _, err = db.Exec(createIndexSQL); err != nil {
		log.Fatalf("Failed to create index on 'identity_code': %v", err)
	}
	log.Println("SQLite database connected and table 'records' is ready.")
	return &SearcherService{db: db}
}

func (s *SearcherService) SearchByID(queryText string) (map[string][]SearchResult, uint64, error) {
	rawQueries := strings.Split(queryText, "\n")
	var queries []string
	for _, q := range rawQueries {
		trimmed := strings.TrimSpace(q)
		if trimmed != "" {
			queries = append(queries, trimmed)
		}
	}

	if len(queries) == 0 {
		return make(map[string][]SearchResult), 0, nil
	}

	querySQL := "SELECT file_path, sheet_name, header_row_json, data_row_json FROM records WHERE identity_code = ?"
	stmt, err := s.db.Prepare(querySQL)
	if err != nil {
		return nil, 0, err
	}
	defer stmt.Close()

	resultsByQuery := make(map[string][]SearchResult)
	var totalHits uint64

	for _, identityCode := range queries {
		rows, err := stmt.Query(identityCode)
		if err != nil {
			log.Printf("Error querying for ID %s: %v", identityCode, err)
			continue
		}

		var currentQueryResults []SearchResult
		foundResults := make(map[string]bool)

		for rows.Next() {
			var filePath, sheetName, headerJSON, dataRowJSON string
			if err := rows.Scan(&filePath, &sheetName, &headerJSON, &dataRowJSON); err != nil {
				log.Printf("Error scanning row: %v", err)
				continue
			}
			resultKey := filePath + sheetName + dataRowJSON
			if foundResults[resultKey] {
				continue
			}
			var header, dataRow []string
			_ = json.Unmarshal([]byte(headerJSON), &header)
			_ = json.Unmarshal([]byte(dataRowJSON), &dataRow)
			if header == nil {
				header = []string{}
			}
			if dataRow == nil {
				dataRow = []string{}
			}
			currentQueryResults = append(currentQueryResults, SearchResult{
				FilePath:  filePath,
				SheetName: sheetName,
				Header:    header,
				DataRow:   dataRow,
			})
			foundResults[resultKey] = true
		}
		rows.Close()

		if len(currentQueryResults) > 0 {
			resultsByQuery[identityCode] = currentQueryResults
			totalHits += uint64(len(currentQueryResults))
		}
	}

	return resultsByQuery, totalHits, nil
}

// 其他方法保持不变 (IndexExcelFile, ClearIndex, GetDB)
func (s *SearcherService) IndexExcelFile(tx *sql.Tx, path string, f *excelize.File) (int, error) {
	stmt, err := tx.Prepare("INSERT OR REPLACE INTO records(identity_code, file_path, sheet_name, header_row_json, data_row_json) VALUES(?, ?, ?, ?, ?)")
	if err != nil {
		return 0, fmt.Errorf("failed to prepare statement: %w", err)
	}
	defer stmt.Close()
	var rowsIndexed int
	for _, sheetName := range f.GetSheetList() {
		rows, err := f.GetRows(sheetName, excelize.Options{RawCellValue: true})
		if err != nil {
			log.Printf("Warning: cannot get rows from sheet %s in file %s: %v", sheetName, path, err)
			continue
		}
		if len(rows) < 2 {
			continue
		}
		header := rows[0]
		headerJSON, _ := json.Marshal(header)
		for _, dataRow := range rows[1:] {
			dataRowJSON, _ := json.Marshal(dataRow)
			for _, cellValue := range dataRow {
				trimmedCell := strings.TrimSpace(cellValue)
				if len(trimmedCell) > 5 {
					if _, err := stmt.Exec(trimmedCell, path, sheetName, headerJSON, dataRowJSON); err != nil {
						log.Printf("Warning: failed to insert data for key '%s': %v", trimmedCell, err)
					}
				}
			}
			rowsIndexed++
		}
	}
	return rowsIndexed, nil
}
func (s *SearcherService) ClearIndex() error {
	_, err := s.db.Exec("DELETE FROM records; VACUUM;")
	return err
}
func (s *SearcherService) GetDB() *sql.DB {
	return s.db
}
