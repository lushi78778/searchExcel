// main.go (V2.1 最終優化版)
package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // 純 Go 的 SQLite 驅動

	"github.com/shakinm/xlsReader/xls"
	"github.com/xuri/excelize/v2"
)

const dbFile = "./data_index.db"
const rootPath = "./files"

// 檢查並建立 files 資料夾的輔助函數
func ensureFilesDirExists() bool {
	if _, err := os.Stat(rootPath); os.IsNotExist(err) {
		log.Printf("提示：找不到必要的 '%s' 資料夾。", rootPath)
		log.Println("已為您自動建立。")
		os.Mkdir(rootPath, 0755)
		log.Printf("請將您所有的 Excel 檔案放入 '%s' 資料夾後，再重新執行此操作。", rootPath)
		return false
	}
	return true
}

// --- 統計功能 ---
func runStatistics() {
	if !ensureFilesDirExists() {
		return
	}
	var totalRows int64
	var successCount, errorCount, skippedCount int
	var failedFiles []string
	fmt.Println("開始遞迴統計所有 Excel 檔案的行數...")
	err := filepath.WalkDir(rootPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		lowerCaseName := strings.ToLower(d.Name())
		if !strings.HasSuffix(lowerCaseName, ".xlsx") && !strings.HasSuffix(lowerCaseName, ".xls") {
			skippedCount++
			return nil
		}
		var fileRows int
		var openErr error
		if strings.HasSuffix(lowerCaseName, ".xlsx") {
			f, err := excelize.OpenFile(path)
			if err != nil {
				openErr = err
			} else {
				for _, sheetName := range f.GetSheetList() {
					rows, err := f.GetRows(sheetName, excelize.Options{RawCellValue: true})
					if err != nil {
						fmt.Printf("警告: 無法獲取檔案 %s 中工作表 %s 的行: %v\n", path, sheetName, err)
						continue
					}
					fileRows += len(rows)
				}
				f.Close()
			}
		} else { // .xls
			workbook, err := xls.OpenFile(path)
			if err != nil {
				openErr = err
			} else {
				for i := 0; i < workbook.GetNumberSheets(); i++ {
					sheet, err := workbook.GetSheet(i)
					if err != nil {
						fmt.Printf("警告: 無法獲取檔案 %s 中工作表 %d 的行: %v\n", path, i, err)
						continue
					}
					if sheet != nil {
						fileRows += int(sheet.GetNumberRows())
					}
				}
			}
		}
		if openErr == nil {
			fmt.Printf("檔名: %s, 行數: %d\n", path, fileRows)
			totalRows += int64(fileRows)
			successCount++
		} else {
			fmt.Printf("無法處理檔案 %s: %v\n", path, openErr)
			errorCount++
			failedFiles = append(failedFiles, path)
		}
		return nil
	})
	if err != nil {
		log.Fatalf("遍歷目錄時出錯: %v", err)
	}
	fmt.Println("===================================")
	fmt.Println("             處理結果匯總")
	fmt.Println("-----------------------------------")
	fmt.Printf("成功處理檔案數: %d\n", successCount)
	fmt.Printf("跳過非Excel檔案數: %d\n", skippedCount)
	fmt.Printf("無法處理的檔案數: %d\n", errorCount)
	fmt.Printf("所有成功檔案的總行數為: %d\n", totalRows)
	fmt.Println("-----------------------------------")
	if len(failedFiles) > 0 {
		fmt.Println("以下是無法處理的檔案列表:")
		for _, filePath := range failedFiles {
			fmt.Println(filePath)
		}
		fmt.Println("===================================")
	}
}

// --- 索引功能 ---
func setupDatabase() (*sql.DB, error) {
	db, err := sql.Open("sqlite", dbFile)
	if err != nil {
		return nil, err
	}
	createTableSQL := `CREATE TABLE records (id INTEGER PRIMARY KEY, identity_code TEXT NOT NULL, file_path TEXT, sheet_name TEXT, header_row_json TEXT, data_row_json TEXT);`
	_, err = db.Exec(createTableSQL)
	if err != nil {
		return nil, err
	}
	createIndexSQL := `CREATE INDEX idx_identity_code ON records (identity_code);`
	_, err = db.Exec(createIndexSQL)
	if err != nil {
		return nil, err
	}
	return db, nil
}

func buildIndex() {
	if !ensureFilesDirExists() {
		return
	}
	log.Println("開始最終索引構建 (僅處理 .xlsx 檔案)...")
	startTime := time.Now()
	os.Remove(dbFile)
	db, err := setupDatabase()
	if err != nil {
		log.Fatalf("資料庫初始化失敗: %v", err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		log.Fatalf("開啟事務失敗: %v", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare("INSERT INTO records(identity_code, file_path, sheet_name, header_row_json, data_row_json) VALUES(?, ?, ?, ?, ?)")
	if err != nil {
		log.Fatalf("準備插入語句失敗: %v", err)
	}
	defer stmt.Close()
	var totalRows, fileCount, errorCount int64
	filepath.WalkDir(rootPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".xlsx") {
			return nil
		}
		fileCount++
		fmt.Printf("正在索引文件 (%d): %s\n", fileCount, path)
		f, err := excelize.OpenFile(path)
		if err != nil {
			log.Printf("警告: 打開 .xlsx 檔案 %s 失敗: %v", path, err)
			errorCount++
			return nil
		}
		defer f.Close()
		for _, sheetName := range f.GetSheetList() {
			rows, err := f.GetRows(sheetName, excelize.Options{RawCellValue: true})
			if err != nil {
				log.Printf("警告: 讀取工作表 %s 失敗: %v", sheetName, err)
				continue
			}
			if len(rows) < 2 {
				continue
			}
			header := rows[0]
			headerJSON, _ := json.Marshal(header)
			for _, dataRow := range rows[1:] {
				totalRows++
				dataRowJSON, _ := json.Marshal(dataRow)
				for _, cellValue := range dataRow {
					trimmedCell := strings.TrimSpace(cellValue)
					if len(trimmedCell) > 5 {
						if _, err := stmt.Exec(trimmedCell, path, sheetName, headerJSON, dataRowJSON); err != nil {
							log.Printf("警告: 插入資料失敗: %v", err)
						}
					}
				}
			}
		}
		return nil
	})
	if err := tx.Commit(); err != nil {
		log.Fatalf("提交事務失敗: %v", err)
	}
	duration := time.Since(startTime)
	log.Println("===================================")
	log.Printf("🚀 索引構建大功告成！\n")
	log.Printf("總耗時: %.2f 秒\n", duration.Seconds())
	log.Printf("共索引 .xlsx 檔案: %d 個 (失敗 %d 個)\n", fileCount, errorCount)
	log.Printf("共索引資料行: %d 行\n", totalRows)
	log.Println("您的搜尋系統已就緒！")
}

// --- 搜尋功能 ---
func searchByID(identityCode string) {
	db, err := sql.Open("sqlite", dbFile)
	if err != nil {
		log.Fatalf("打開資料庫失敗: %v", err)
	}
	defer db.Close()
	querySQL := "SELECT file_path, sheet_name, header_row_json, data_row_json FROM records WHERE identity_code = ?"
	rows, err := db.Query(querySQL, identityCode)
	if err != nil {
		log.Fatalf("查詢失敗: %v", err)
	}
	defer rows.Close()
	var matchCount int
	foundResults := make(map[string]bool)
	for rows.Next() {
		var filePath, sheetName, headerJSON, dataRowJSON string
		if err := rows.Scan(&filePath, &sheetName, &headerJSON, &dataRowJSON); err != nil {
			log.Printf("讀取查詢結果失敗: %v", err)
			continue
		}
		resultKey := filePath + sheetName + dataRowJSON
		if foundResults[resultKey] {
			continue
		}
		matchCount++
		var header, dataRow []string
		json.Unmarshal([]byte(headerJSON), &header)
		json.Unmarshal([]byte(dataRowJSON), &dataRow)
		fmt.Println("-----------------------------------")
		fmt.Printf("找到匹配項 #%d\n", matchCount)
		fmt.Printf("檔案位置: %s\n", filePath)
		fmt.Printf("工作表名: %s\n", sheetName)
		fmt.Printf("表頭: %v\n", header)
		fmt.Printf("資料: %v\n", dataRow)
		foundResults[resultKey] = true
	}
	if matchCount == 0 {
		fmt.Println("在資料庫中未找到任何匹配的結果。")
	} else {
		fmt.Println("-----------------------------------")
		fmt.Printf("查詢完畢，共找到 %d 個不重複的匹配行。\n", matchCount)
	}
}

// --- 程式主入口 ---
func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Println("\n===================================")
		fmt.Println("  歡迎使用 Excel 資料檢索系統")
		fmt.Println("===================================")
		fmt.Println("  [1] 依身分證號搜尋資料")
		fmt.Println("  [2] 重建資料索引 (注意：會覆蓋舊資料)")
		fmt.Println("  [3] 統計檔案行數")
		fmt.Println("  [q] 離開程式")
		fmt.Println("-----------------------------------")
		fmt.Print("請輸入選項 [1, 2, 3, q] 並按下 Enter: ")

		scanner.Scan()
		choice := strings.TrimSpace(scanner.Text())

		switch choice {
		case "1":
			// 【新增】在要求輸入ID前，先檢查資料庫是否存在
			if _, err := os.Stat(dbFile); os.IsNotExist(err) {
				fmt.Println("\n錯誤：尚未建立搜尋索引。")
				fmt.Println("請先在主選單選擇 [2] 來建立資料庫。")
				break // 中斷 switch，回到主選單
			}

			fmt.Print("請輸入要搜尋的完整身分證號: ")
			scanner.Scan()
			idToSearch := strings.TrimSpace(scanner.Text())
			if idToSearch != "" {
				searchByID(idToSearch)
			}
		case "2":
			if _, err := os.Stat(dbFile); err == nil {
				fmt.Print("警告：索引資料庫 'data_index.db' 已存在。您確定要刪除舊的資料庫並重新建立嗎？(y/N): ")
				scanner.Scan()
				confirm := strings.ToLower(strings.TrimSpace(scanner.Text()))
				if confirm != "y" {
					fmt.Println("操作已取消。")
					break
				}
			}
			fmt.Println("即將開始重建索引，此過程可能需要幾分鐘...")
			buildIndex()
		case "3":
			runStatistics()
		case "q", "Q":
			fmt.Println("感謝使用，程式即將離開。")
			time.Sleep(1 * time.Second)
			return
		default:
			fmt.Println("無效的選項，請重新輸入。")
		}
		fmt.Println("\n按 Enter 鍵返回主選單...")
		scanner.Scan()
	}
}
