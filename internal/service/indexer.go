// internal/service/indexer.go
package service

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"searchExcel/internal/sse"
	"strings"

	"github.com/xuri/excelize/v2"
)

type IndexerService struct {
	searcher *SearcherService
	broker   *sse.Broker
}

func NewIndexerService(ss *SearcherService) *IndexerService {
	return &IndexerService{
		searcher: ss,
		broker:   sse.GetBroker(),
	}
}

// processAndIndexDirectory 的邏輯變為協調事務和檔案處理
func (s *IndexerService) processAndIndexDirectory(dirPath string) {
	log.Printf("Starting to process and index directory: %s", dirPath)

	var filesToIndex []string
	filepath.WalkDir(dirPath, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".xlsx") {
			filesToIndex = append(filesToIndex, path)
		}
		return nil
	})

	totalFiles := len(filesToIndex)
	log.Printf("Found %d '.xlsx' files to index.", totalFiles)
	s.broker.Notify(sse.ProgressUpdate{Step: "indexing", Message: fmt.Sprintf("找到 %d 個檔案準備建立索引...", totalFiles), Total: totalFiles})

	// 開啟資料庫事務
	db := s.searcher.GetDB()
	tx, err := db.Begin()
	if err != nil {
		log.Printf("FATAL: Failed to begin transaction: %v", err)
		s.broker.Log("ERROR", "無法開啟資料庫事務，索引中斷。")
		return
	}
	defer tx.Rollback() // 如果中途出錯，確保回滾

	for i, path := range filesToIndex {
		fileName := filepath.Base(path)

		s.broker.Notify(sse.ProgressUpdate{
			Step:      "indexing",
			Filename:  fileName,
			Processed: i + 1,
			Total:     totalFiles,
		})

		f, err := excelize.OpenFile(path)
		if err != nil {
			log.Printf("Warning: cannot open file %s: %v", path, err)
			continue
		}

		// 在事務中處理單個檔案的索引
		if _, err := s.searcher.IndexExcelFile(tx, path, f); err != nil {
			log.Printf("Failed to index file %s: %v", path, err)
		}

		f.Close()
	}

	// 提交事務
	if err := tx.Commit(); err != nil {
		log.Printf("FATAL: Failed to commit transaction: %v", err)
		s.broker.Log("ERROR", "提交資料庫事務失敗，索引可能不完整。")
		return
	}

	s.broker.Notify(sse.ProgressUpdate{Step: "finished", Message: "所有檔案索引完成！", Processed: totalFiles, Total: totalFiles})
	log.Printf("Finished processing and indexing directory: %s", dirPath)
}
