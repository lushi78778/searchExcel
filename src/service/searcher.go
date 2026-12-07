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

var ErrTooManyQueries = errors.New("一次最多搜索 100 个不同关键词，请分批查询")

const searchResultLimit = 200

type SearchOptions struct {
	IgnoreCase bool
	Contains   bool
}

type SearchResult struct {
	FilePath  string
	SheetName string
	RowNumber int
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
	// 一个服务实例串行执行 SQLite 写入和 WAL 检查点，避免连接间争抢同一文件。
	db.SetMaxOpenConns(1)
	const pragmas = `
	PRAGMA busy_timeout=5000;
	PRAGMA journal_mode=WAL;
	PRAGMA synchronous=NORMAL;
	PRAGMA cache_size=-32768;
	PRAGMA temp_store=MEMORY;
	`
	if _, err = db.Exec(pragmas); err != nil {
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
	return s.SearchWithOptions(context.Background(), queryText, SearchOptions{})
}

func (s *SearcherService) SearchByIDContext(ctx context.Context, queryText string) (map[string][]SearchResult, uint64, error) {
	return s.SearchWithOptions(ctx, queryText, SearchOptions{})
}

func (s *SearcherService) SearchWithOptions(ctx context.Context, queryText string, opts SearchOptions) (map[string][]SearchResult, uint64, error) {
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
		return nil, 0, ErrTooManyQueries
	}
	if len(queries) == 0 {
		return make(map[string][]SearchResult), 0, nil
	}

	cellCond, legacyCond := "k.value=?", "identity_code=?"
	switch {
	case opts.Contains && opts.IgnoreCase:
		cellCond, legacyCond = "INSTR(LOWER(k.value),LOWER(?))>0", "INSTR(LOWER(identity_code),LOWER(?))>0"
	case opts.Contains:
		cellCond, legacyCond = "INSTR(k.value,?)>0", "INSTR(identity_code,?)>0"
	case opts.IgnoreCase:
		cellCond, legacyCond = "LOWER(k.value)=LOWER(?)", "LOWER(identity_code)=LOWER(?)"
	}

	matchRows := "SELECT k.row_id FROM cell_keys k WHERE " + cellCond
	if opts.Contains || opts.IgnoreCase {
		// 同一行的多个单元格可能命中同一个关键词，先折叠成一条行身份。
		matchRows = "SELECT DISTINCT k.row_id FROM cell_keys k WHERE " + cellCond
	}
	prepare := s.db.PrepareContext
	var candidateIDs [][]int64
	if opts.Contains && canUseContainsDFA(queries) {
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, 0, err
		}
		defer tx.Rollback()
		candidateIDs, err = findContainsRows(ctx, tx, queries, opts.IgnoreCase)
		if err != nil {
			return nil, 0, err
		}
		// 在同一个读事务中取行，避免索引更新后行 ID 指向新数据。
		prepare = tx.PrepareContext
		matchRows = "SELECT value AS row_id FROM json_each(?)"
	}
	querySQL := `SELECT file_path,sheet_name,row_number,header_row_json,data_row_json FROM (
	 SELECT s.file_path,s.sheet_name,r.row_number,s.header_json AS header_row_json,r.data_json AS data_row_json FROM (` + matchRows + `) k
	 JOIN excel_rows r ON r.id=k.row_id JOIN excel_sheets s ON s.id=r.sheet_id
 UNION ALL
 SELECT DISTINCT file_path,sheet_name,0 AS row_number,header_row_json,data_row_json FROM records WHERE ` + legacyCond + `
	 ) ORDER BY file_path,sheet_name,CASE WHEN row_number=0 THEN 1 ELSE 0 END,row_number LIMIT ?`
	stmt, err := prepare(ctx, querySQL)
	if err != nil {
		return nil, 0, err
	}
	defer stmt.Close()

	resultsByQuery := make(map[string][]SearchResult)
	var totalHits uint64
	canonicalPaths := map[string]string{}

	type contentDedupKey struct {
		filePath  string
		sheetName string
		dataJSON  string
	}
	type rowDedupKey struct {
		filePath  string
		sheetName string
		rowNumber int
		dataJSON  string
	}

	for i, identityCode := range queries {
		cellQuery := identityCode
		if candidateIDs != nil {
			encoded, _ := json.Marshal(candidateIDs[i])
			cellQuery = string(encoded)
		}
		rows, err := stmt.QueryContext(ctx, cellQuery, identityCode, searchResultLimit)
		if err != nil {
			return nil, 0, err
		}

		var currentQueryResults []SearchResult
		seenRows := make(map[rowDedupKey]struct{})
		seenContent := make(map[contentDedupKey]struct{})

		for rows.Next() {
			var filePath, sheetName, headerJSON, dataRowJSON string
			var rowNumber int
			if err := rows.Scan(&filePath, &sheetName, &rowNumber, &headerJSON, &dataRowJSON); err != nil {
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
			dedupData := dataRowJSON
			if len(dataRow) == 0 {
				dedupData = "[]"
			}
			contentKey := contentDedupKey{filePath: filePath, sheetName: sheetName, dataJSON: dedupData}
			if rowNumber > 0 {
				rowKey := rowDedupKey{filePath: filePath, sheetName: sheetName, rowNumber: rowNumber, dataJSON: dedupData}
				if _, dup := seenRows[rowKey]; dup {
					continue
				}
				seenRows[rowKey] = struct{}{}
				seenContent[contentKey] = struct{}{}
			} else {
				if _, dup := seenContent[contentKey]; dup {
					continue
				}
				seenContent[contentKey] = struct{}{}
			}
			currentQueryResults = append(currentQueryResults, SearchResult{
				FilePath:  filePath,
				SheetName: sheetName,
				RowNumber: rowNumber,
				Header:    header,
				DataRow:   dataRow,
			})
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
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
	return s.db.Close()
}
