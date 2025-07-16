// internal/controller/system.go
package controller

import (
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"searchExcel/internal/config"
	"searchExcel/internal/service"
	"searchExcel/internal/sse"
	"strings"

	"github.com/gin-gonic/gin"
)

// SystemController 負責處理系統級的管理請求，如清除資料、重建索引、下載檔案等
type SystemController struct {
	fileService   *service.FileService
	searchService *service.SearcherService
	broker        *sse.Broker
}

// NewSystemController 建立一個新的 SystemController 實例
func NewSystemController(fs *service.FileService, ss *service.SearcherService) *SystemController {
	return &SystemController{
		fileService:   fs,
		searchService: ss,
		broker:        sse.GetBroker(),
	}
}

// StreamProgress 處理 SSE 連接，向客戶端即時推送進度事件
func (ctl *SystemController) StreamProgress(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Access-Control-Allow-Origin", "*")

	messageChan := make(chan string)

	// 【核心修正】呼叫公開方法來註冊客戶端
	ctl.broker.AddClient(messageChan)

	defer func() {
		// 【核心修正】呼叫公開方法來移除客戶端
		ctl.broker.RemoveClient(messageChan)
		log.Println("SSE client connection closed.")
	}()

	c.Stream(func(w io.Writer) bool {
		if msg, ok := <-messageChan; ok {
			c.SSEvent("message", msg)
			return true
		}
		return false
	})
}

// DownloadFile 處理檔案下載請求
func (ctl *SystemController) DownloadFile(c *gin.Context) {
	userPath := c.Query("path")
	if userPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "File path is required"})
		return
	}
	baseDir, err := filepath.Abs(config.Conf.Paths.FilesPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server configuration error"})
		return
	}
	requestedPath, err := filepath.Abs(filepath.Join(baseDir, filepath.Clean(userPath)))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid file path"})
		return
	}
	if !strings.HasPrefix(requestedPath, baseDir) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied: You are not allowed to access this path"})
		return
	}
	if _, err := os.Stat(requestedPath); os.IsNotExist(err) {
		c.JSON(http.StatusNotFound, gin.H{"error": "File not found"})
		return
	}
	c.File(requestedPath)
}

// ClearAllData 處理清除所有資料的請求
func (ctl *SystemController) ClearAllData(c *gin.Context) {
	if err := ctl.searchService.ClearIndex(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to clear index: " + err.Error()})
		return
	}
	if err := ctl.fileService.ClearAllFiles(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to clear files: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "All data and indexes have been cleared."})
}

// RebuildIndex 處理完整重建索引的請求
func (ctl *SystemController) RebuildIndex(c *gin.Context) {
	log.Println("Rebuild request received. Clearing old index first...")
	if err := ctl.searchService.ClearIndex(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to clear index before rebuilding: " + err.Error()})
		return
	}
	ctl.fileService.RebuildIndex()
	c.JSON(http.StatusOK, gin.H{"message": "Index rebuilding process started in the background."})
}
