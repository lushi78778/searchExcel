package controller

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"searchExcel/internal/config"
	"searchExcel/internal/service"
	"searchExcel/internal/sse"
)

type SystemController struct {
	fileService   *service.FileService
	searchService *service.SearcherService
	broker        *sse.Broker
	statsMu       sync.Mutex
	statsVersion  int64
	statsValid    bool
	statsFiles    int
	statsKeys     int
}

func NewSystemController(fs *service.FileService, ss *service.SearcherService) *SystemController {
	return &SystemController{fileService: fs, searchService: ss, broker: sse.GetBroker()}
}
func (ctl *SystemController) StreamProgress(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	client := make(chan string, 16)
	ctl.broker.AddClient(client)
	defer ctl.broker.RemoveClient(client)
	c.Writer.Flush()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case data := <-client:
			fmt.Fprintf(c.Writer, "data: %s\n\n", data)
			c.Writer.Flush()
		case <-ticker.C:
			data, _ := json.Marshal(ctl.broker.Snapshot())
			fmt.Fprintf(c.Writer, "data: %s\n\n", data)
			c.Writer.Flush()
		}
	}
}
func (ctl *SystemController) Status(c *gin.Context) {
	var files, keys int
	// 整理期间直接返回任务快照，避免查询统计时等待写事务。
	job := ctl.broker.Snapshot()
	if !job.Running {
		ctl.statsMu.Lock()
		if !ctl.statsValid || ctl.statsVersion != job.Updated {
			err := ctl.searchService.GetDB().QueryRow(`SELECT COUNT(*) FROM (SELECT file_path FROM records UNION SELECT file_path FROM excel_sheets)`).Scan(&files)
			if err == nil {
				err = ctl.searchService.GetDB().QueryRow(`SELECT (SELECT COUNT(*) FROM records)+(SELECT COUNT(*) FROM cell_keys)`).Scan(&keys)
			}
			if err != nil {
				ctl.statsMu.Unlock()
				c.JSON(500, gin.H{"error": "搜索数据暂时无法读取，请稍后重试"})
				return
			}
			ctl.statsFiles, ctl.statsKeys = files, keys
			ctl.statsValid = true
			ctl.statsVersion = job.Updated
		}
		files, keys = ctl.statsFiles, ctl.statsKeys
		ctl.statsMu.Unlock()
	}
	writable := true
	hint := ""
	probe, err := os.CreateTemp(config.Conf.Paths.FilesPath, ".权限检查-")
	if err != nil {
		writable = false
		hint = "上传目录不可写，请检查 Docker 文件共享设置和 files 目录权限"
	} else {
		name := probe.Name()
		probe.Close()
		os.Remove(name)
	}
	_, loErr := os.Stat(config.Conf.Paths.LibreofficePath)
	c.JSON(200, gin.H{"job": job, "indexed_files": files, "indexed_values": keys, "writable": writable, "hint": hint, "xls_available": loErr == nil})
}
func (ctl *SystemController) DownloadFile(c *gin.Context) {
	path := c.Query("path")
	if path == "" {
		c.JSON(400, gin.H{"error": "请选择要下载的文件"})
		return
	}
	base, err := filepath.EvalSymlinks(config.Conf.Paths.FilesPath)
	if err != nil {
		c.JSON(500, gin.H{"error": "文件目录暂时不可用"})
		return
	}
	base, _ = filepath.Abs(base)
	requested := path
	if !filepath.IsAbs(path) {
		// 兼容旧记录中的 files/ 前缀，以及相对于上传根目录的路径。
		abs, _ := filepath.Abs(path)
		rel, _ := filepath.Rel(base, abs)
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			requested = abs
		} else {
			requested = filepath.Join(base, path)
		}
	}
	resolved, err := filepath.EvalSymlinks(requested)
	if err != nil {
		c.JSON(404, gin.H{"error": "文件不存在，可能已被移动或清理，请重新上传"})
		return
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		c.JSON(403, gin.H{"error": "只能下载已上传的文件"})
		return
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		c.JSON(404, gin.H{"error": "文件不存在"})
		return
	}
	c.FileAttachment(resolved, filepath.Base(resolved))
}
func (ctl *SystemController) ClearAllData(c *gin.Context) {
	if !ctl.broker.TryStart("正在清空已上传文件和搜索数据…") {
		c.JSON(409, gin.H{"error": service.ErrBusy.Error()})
		return
	}
	if err := ctl.fileService.ClearAllFiles(); err != nil {
		ctl.finishError(c, err)
		return
	}
	if err := ctl.searchService.ClearIndex(); err != nil {
		ctl.finishError(c, err)
		return
	}
	ctl.broker.Notify(sse.ProgressUpdate{Step: "finished", Message: "已清空全部数据，可以重新上传压缩包"})
	c.JSON(200, gin.H{"message": "已清空全部数据"})
}
func (ctl *SystemController) finishError(c *gin.Context, err error) {
	log.Printf("管理操作失败：%v", err)
	msg := "操作未完成，请检查文件目录权限和磁盘空间后重试"
	ctl.broker.Notify(sse.ProgressUpdate{Step: "error", Level: "error", Message: msg})
	c.JSON(500, gin.H{"error": msg})
}
func (ctl *SystemController) RebuildIndex(c *gin.Context) {
	if err := ctl.fileService.RebuildIndex(); err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	c.JSON(202, gin.H{"message": "已开始重新整理，完成前会保留原有搜索数据"})
}
