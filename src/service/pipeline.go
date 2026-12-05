package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xuri/excelize/v2"
)

// 旧 records 表只用于兼容；新索引将表头、数据行和搜索键分开存储。
func initializeSchema(db *sql.DB) error {
	_, err := db.Exec(`
 CREATE TABLE IF NOT EXISTS records (id INTEGER PRIMARY KEY, identity_code TEXT NOT NULL, file_path TEXT, sheet_name TEXT, header_row_json TEXT, data_row_json TEXT);
 CREATE INDEX IF NOT EXISTS idx_identity_code ON records(identity_code);
 CREATE INDEX IF NOT EXISTS idx_records_identity_lower ON records(LOWER(identity_code));
 CREATE INDEX IF NOT EXISTS idx_records_file_path ON records(file_path);
 CREATE TABLE IF NOT EXISTS excel_sheets(id INTEGER PRIMARY KEY,file_path TEXT NOT NULL,sheet_name TEXT NOT NULL,header_json TEXT NOT NULL,UNIQUE(file_path,sheet_name));
 CREATE TABLE IF NOT EXISTS excel_rows(id INTEGER PRIMARY KEY,sheet_id INTEGER NOT NULL,row_number INTEGER NOT NULL,data_json TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS idx_excel_rows_sheet_number ON excel_rows(sheet_id,row_number);
 DROP INDEX IF EXISTS idx_excel_rows_sheet;
 CREATE TABLE IF NOT EXISTS cell_keys(value TEXT NOT NULL,row_id INTEGER NOT NULL,PRIMARY KEY(value,row_id)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS idx_cell_keys_row ON cell_keys(row_id);
 CREATE INDEX IF NOT EXISTS idx_cell_keys_lower ON cell_keys(LOWER(value));
 CREATE TABLE IF NOT EXISTS excel_indexed_files(file_path TEXT PRIMARY KEY,size INTEGER NOT NULL,mtime_ns INTEGER NOT NULL,row_count INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS pending_clear(committed INTEGER PRIMARY KEY CHECK(committed=1));
 CREATE TABLE IF NOT EXISTS pending_batch_delete(committed INTEGER PRIMARY KEY CHECK(committed=1));
 `)
	return err
}

const clearSQL = `DELETE FROM cell_keys; DELETE FROM excel_rows; DELETE FROM excel_sheets; DELETE FROM records; DELETE FROM excel_indexed_files;`

type indexRow struct {
	Number int             `json:"number"`
	Data   json.RawMessage `json:"data"`
	Keys   []string        `json:"keys"`
}
type indexBatch struct {
	path, sheet, header string
	rows                []indexRow
	done                bool
	skipped             bool
	err                 error
}

func readWorkbook(ctx context.Context, path string, f *excelize.File, emit func(indexBatch) error) (int, error) {
	total := 0
	for _, sheet := range f.GetSheetList() {
		iter, err := f.Rows(sheet)
		if err != nil {
			return total, err
		}
		// 切换工作表前关闭迭代器，出错时也要释放资源。
		count, readErr := func() (int, error) {
			defer iter.Close()
			if !iter.Next() {
				return 0, iter.Error()
			}
			header, err := iter.Columns()
			if err != nil {
				return 0, err
			}
			batches := newSheetBatches(path, sheet, header, emit)
			rowNo := 1
			for iter.Next() {
				if err := ctx.Err(); err != nil {
					return batches.count, err
				}
				rowNo++
				cells, err := iter.Columns()
				if err != nil {
					return batches.count, err
				}
				if err := batches.add(rowNo, cells); err != nil {
					return batches.count, err
				}
			}
			if err := iter.Error(); err != nil {
				return batches.count, err
			}
			return batches.count, batches.flush()
		}()
		total += count
		if readErr != nil {
			return total, fmt.Errorf("读取工作表「%s」失败：%w", sheet, readErr)
		}
	}
	return total, nil
}

type sheetBatches struct {
	batch                       indexBatch
	emit                        func(indexBatch) error
	count, keyCount, batchBytes int
}

func newSheetBatches(path, sheet string, header []string, emit func(indexBatch) error) sheetBatches {
	headerJSON, _ := json.Marshal(header)
	return sheetBatches{batch: indexBatch{path: path, sheet: sheet, header: string(headerJSON)}, emit: emit}
}

func (b *sheetBatches) add(rowNo int, cells []string) error {
	keys := make([]string, 0, len(cells))
	seen := make(map[string]bool, len(cells))
	for _, cell := range cells {
		key := strings.TrimSpace(cell)
		if key != "" && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	data, _ := json.Marshal(cells)
	b.batch.rows = append(b.batch.rows, indexRow{rowNo, data, keys})
	b.keyCount += len(keys)
	b.batchBytes += len(data)
	b.count++
	if len(b.batch.rows) >= 128 || b.keyCount >= 2048 || b.batchBytes >= 1<<20 {
		return b.flush()
	}
	return nil
}

func (b *sheetBatches) flush() error {
	if len(b.batch.rows) == 0 {
		return nil
	}
	if err := b.emit(b.batch); err != nil {
		return err
	}
	b.batch.rows = nil
	b.keyCount, b.batchBytes = 0, 0
	return nil
}

type indexWriter struct {
	tx         *sql.Tx
	files      map[string]bool
	sheets     map[string]int64
	statements map[string]*sql.Stmt
	aliases    map[string][]string
	exact      map[string]bool
}

func newIndexWriter(tx *sql.Tx) *indexWriter {
	return &indexWriter{tx: tx, files: map[string]bool{}, sheets: map[string]int64{}, statements: map[string]*sql.Stmt{}}
}
func (w *indexWriter) close() {
	for _, stmt := range w.statements {
		stmt.Close()
	}
}
func (w *indexWriter) prepare(query string) (*sql.Stmt, error) {
	if stmt := w.statements[query]; stmt != nil {
		return stmt, nil
	}
	stmt, err := w.tx.Prepare(query)
	if err == nil {
		w.statements[query] = stmt
	}
	return stmt, err
}
func (w *indexWriter) loadAliases() error {
	if w.aliases != nil {
		return nil
	}
	paths, err := storedPaths(w.tx)
	if err != nil {
		return err
	}
	w.aliases = map[string][]string{}
	w.exact = map[string]bool{}
	for _, stored := range paths {
		w.exact[stored] = true
		key := resolveIndexPath(stored)
		w.aliases[key] = append(w.aliases[key], stored)
	}
	return nil
}

func (w *indexWriter) pruneMissingFiles(present map[string]bool) error {
	if err := w.loadAliases(); err != nil {
		return err
	}
	for path, aliases := range w.aliases {
		if present[path] {
			continue
		}
		for _, stored := range aliases {
			if err := deleteIndexedPath(w.tx, stored); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *indexWriter) beginFile(path string) error {
	if w.files[path] {
		return nil
	}
	if err := w.loadAliases(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, alias := range w.aliases[path] {
		seen[alias] = true
		if err := deleteIndexedPath(w.tx, alias); err != nil {
			return err
		}
	}
	if stored := storeIndexPath(path); w.exact[stored] && !seen[stored] {
		if err := deleteIndexedPath(w.tx, stored); err != nil {
			return err
		}
	}
	w.files[path] = true
	return nil
}

func (w *indexWriter) recordFile(path string, stamp fileStamp, rows int) error {
	statement, err := w.prepare(`INSERT INTO excel_indexed_files(file_path,size,mtime_ns,row_count) VALUES(?,?,?,?)`)
	if err != nil {
		return err
	}
	_, err = statement.Exec(storeIndexPath(path), stamp.size, stamp.mtimeNS, rows)
	return err
}

// 文件在读取中途失去访问权限时，撤掉该文件的部分写入，其余文件继续。
func (w *indexWriter) discardFile(path string) error {
	path = canonicalIndexPath(path)
	if err := w.beginFile(path); err != nil {
		return err
	}
	if err := deleteIndexedPath(w.tx, storeIndexPath(path)); err != nil {
		return err
	}
	for key := range w.sheets {
		if strings.HasPrefix(key, path+"\x00") {
			delete(w.sheets, key)
		}
	}
	return nil
}
func (w *indexWriter) write(batch indexBatch) error {
	// Both callers resolve workbook paths before reading their rows.
	if err := w.beginFile(batch.path); err != nil {
		return err
	}
	if len(batch.rows) == 0 {
		return nil
	}
	sheetKey := batch.path + "\x00" + batch.sheet
	sheetID := w.sheets[sheetKey]
	if sheetID == 0 {
		result, err := w.tx.Exec("INSERT INTO excel_sheets(file_path,sheet_name,header_json) VALUES(?,?,?)", storeIndexPath(batch.path), batch.sheet, batch.header)
		if err != nil {
			return err
		}
		sheetID, err = result.LastInsertId()
		if err != nil {
			return err
		}
		w.sheets[sheetKey] = sheetID
	}
	args := make([]any, 0, len(batch.rows)*3)
	for _, row := range batch.rows {
		args = append(args, sheetID, row.Number, string(row.Data))
	}
	query := "INSERT INTO excel_rows(sheet_id,row_number,data_json) VALUES" + strings.TrimSuffix(strings.Repeat("(?,?,?),", len(batch.rows)), ",") + " RETURNING id,row_number"
	stmt, err := w.prepare(query)
	if err != nil {
		return err
	}
	result, err := stmt.Query(args...)
	if err != nil {
		return err
	}
	ids := make(map[int]int64, len(batch.rows))
	for result.Next() {
		var id int64
		var number int
		if err = result.Scan(&id, &number); err != nil {
			result.Close()
			return err
		}
		ids[number] = id
	}
	err = result.Err()
	result.Close()
	if err != nil {
		return err
	}
	type rowKeys struct {
		ID   int64    `json:"id"`
		Keys []string `json:"keys"`
	}
	keysByRow := make([]rowKeys, 0, len(batch.rows))
	for _, row := range batch.rows {
		id, ok := ids[row.Number]
		if !ok {
			return fmt.Errorf("行索引写入不完整")
		}
		keysByRow = append(keysByRow, rowKeys{ID: id, Keys: row.Keys})
	}
	keysJSON, err := json.Marshal(keysByRow)
	if err != nil {
		return err
	}
	// Bind a single document for the bounded batch instead of two SQL parameters per key.
	const insertKeys = `INSERT INTO cell_keys(value,row_id)
	 SELECT key.value, json_extract(row.value,'$.id')
	 FROM json_each(?) AS row CROSS JOIN json_each(row.value,'$.keys') AS key`
	keyStmt, err := w.prepare(insertKeys)
	if err != nil {
		return err
	}
	_, err = keyStmt.Exec(string(keysJSON))
	return err
}
