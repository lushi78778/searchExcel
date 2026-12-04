package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"

	"github.com/xuri/excelize/v2"
	_ "modernc.org/sqlite"

	"github.com/lushi78778/searchExcel/src/config"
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

// OpenSearcher 打开指定路径（或 ":memory:"）的 SQLite 数据库并初始化表结构。
func OpenSearcher(dbPath string) (*SearcherService, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA busy_timeout=5000;"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err = initializeSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &SearcherService{db: db}, nil
}

func NewSearcherService() *SearcherService {
	ss, err := OpenSearcher(config.Conf.Database.Path)
	if err != nil {
		log.Fatalf("搜索数据库初始化失败：%v", err)
	}
	log.Println("搜索数据库已就绪。")
	return ss
}

func (s *SearcherService) SearchByID(queryText string) (map[string][]SearchResult, uint64, error) {
	rawQueries := strings.Split(queryText, "\n")
	var queries []string
	seen := make(map[string]bool)
	for _, q := range rawQueries {
		trimmed := strings.TrimSpace(q)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			queries = append(queries, trimmed)
		}
	}

	if len(queries) > 100 {
		return nil, 0, errors.New("一次最多搜索 100 个不同关键词，请分批查询")
	}
	if len(queries) == 0 {
		return make(map[string][]SearchResult), 0, nil
	}

	querySQL := `SELECT file_path,sheet_name,header_row_json,data_row_json FROM (
 SELECT file_path,sheet_name,header_row_json,data_row_json FROM records WHERE identity_code=?
 UNION
 SELECT s.file_path,s.sheet_name,s.header_json,r.data_json FROM cell_keys k
 JOIN excel_rows r ON r.id=k.row_id JOIN excel_sheets s ON s.id=r.sheet_id WHERE k.value=?
 ) ORDER BY file_path,sheet_name LIMIT 200`
	stmt, err := s.db.Prepare(querySQL)
	if err != nil {
		return nil, 0, err
	}
	defer stmt.Close()

	resultsByQuery := make(map[string][]SearchResult)
	var totalHits uint64
	canonicalPaths := map[string]string{}

	for _, identityCode := range queries {
		rows, err := stmt.Query(identityCode, identityCode)
		if err != nil {
			return nil, 0, err
		}

		var currentQueryResults []SearchResult
		foundResults := make(map[string]bool)

		for rows.Next() {
			var filePath, sheetName, headerJSON, dataRowJSON string
			if err := rows.Scan(&filePath, &sheetName, &headerJSON, &dataRowJSON); err != nil {
				rows.Close()
				return nil, 0, err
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
			canonical, ok := canonicalPaths[filePath]
			if !ok {
				canonical = resolveIndexPath(filePath)
				canonicalPaths[filePath] = canonical
			}
			filePath = canonical
			keyJSON, _ := json.Marshal([]any{filePath, sheetName, dataRow})
			resultKey := string(keyJSON)
			if foundResults[resultKey] {
				continue
			}
			currentQueryResults = append(currentQueryResults, SearchResult{
				FilePath:  filePath,
				SheetName: sheetName,
				Header:    header,
				DataRow:   dataRow,
			})
			foundResults[resultKey] = true
		}
		rowErr := rows.Err()
		rows.Close()
		if rowErr != nil {
			return nil, 0, rowErr
		}

		if len(currentQueryResults) > 0 {
			resultsByQuery[identityCode] = currentQueryResults
			totalHits += uint64(len(currentQueryResults))
		}
	}

	return resultsByQuery, totalHits, nil
}

// IndexExcelFile 在调用方事务中替换单个文件的索引。
func (s *SearcherService) IndexExcelFile(tx *sql.Tx, path string, f *excelize.File) (int, error) {
	path = canonicalIndexPath(path)
	writer := newIndexWriter(tx)
	defer writer.close()
	if err := writer.beginFile(path); err != nil {
		return 0, err
	}
	return readWorkbook(context.Background(), path, f, writer.write)
}

func (s *SearcherService) ClearIndex() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(clearSQL); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.compactIndex()
}

func (s *SearcherService) compactIndex() error {
	// 重建并截断 data.db，彻底清除空闲页历史数据残留并立即释放磁盘占用；
	// 原地重写不改变文件 inode，兼容 Docker 单文件挂载。
	if _, err := s.db.Exec("VACUUM;"); err != nil {
		return err
	}
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
	return nil
}

func (s *SearcherService) GetDB() *sql.DB {
	return s.db
}

func (s *SearcherService) Close() error {
	return s.db.Close()
}
