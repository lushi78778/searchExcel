package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
)

const (
	writableOKCacheTTL   = 60 * time.Second
	writableFailCacheTTL = 5 * time.Second
)

type SystemHandler struct {
	fileService   *service.FileService
	searchService *service.SearcherService
	broker        *sse.Broker
	statsMu       sync.Mutex
	statsVersion  int64
	statsValid    bool
	statsFiles    int
	statsKeys     int
	writableMu    sync.Mutex
	writablePath  string
	writableVal   bool
	writableHint  string
	writableAt    time.Time
}

func NewSystemHandler(fs *service.FileService, ss *service.SearcherService, broker *sse.Broker) *SystemHandler {
	return &SystemHandler{fileService: fs, searchService: ss, broker: broker}
}

func (h *SystemHandler) StreamProgress(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	client := make(chan string, 256)
	h.broker.AddClient(client)
	defer h.broker.RemoveClient(client)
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
			data, _ := json.Marshal(h.broker.Snapshot())
			fmt.Fprintf(c.Writer, "data: %s\n\n", data)
			c.Writer.Flush()
		}
	}
}

func (h *SystemHandler) Status(c *gin.Context) {
	var files, keys int
	// 整理期间直接返回任务快照，避免查询统计时等待写事务。
	job := h.broker.Snapshot()
	if !job.Running {
		h.statsMu.Lock()
		if !h.statsValid || h.statsVersion != job.Updated {
			err := h.searchService.GetDB().QueryRow(`SELECT COUNT(*) FROM (SELECT file_path FROM records UNION SELECT file_path FROM excel_sheets)`).Scan(&files)
			if err == nil {
				err = h.searchService.GetDB().QueryRow(`SELECT (SELECT COUNT(*) FROM records)+(SELECT COUNT(*) FROM cell_keys)`).Scan(&keys)
			}
			if err != nil {
				h.statsMu.Unlock()
				c.JSON(http.StatusInternalServerError, gin.H{"error": "搜索数据暂时无法读取，请稍后重试"})
				return
			}
			h.statsFiles, h.statsKeys = files, keys
			h.statsValid = true
			h.statsVersion = job.Updated
		}
		files, keys = h.statsFiles, h.statsKeys
		h.statsMu.Unlock()
	}
	writable, hint := h.checkWritable(job.Running)
	c.JSON(http.StatusOK, gin.H{
		"job":            job,
		"logs":           h.broker.Logs(),
		"indexed_files":  files,
		"indexed_values": keys,
		"writable":       writable,
		"hint":           hint,
		"xls_available":  true,
	})
}

func (h *SystemHandler) checkWritable(running bool) (bool, string) {
	filesPath := config.Conf.Paths.FilesPath
	h.writableMu.Lock()
	defer h.writableMu.Unlock()
	// 任务运行（尤其是清空、解压、整理）期间不在资料目录创建探测文件，避免并发文件移动冲突。
	if running {
		if h.writablePath == filesPath {
			return h.writableVal, h.writableHint
		}
		return true, ""
	}
	now := time.Now()
	if h.writablePath == filesPath && !h.writableAt.IsZero() {
		ttl := writableFailCacheTTL
		if h.writableVal {
			ttl = writableOKCacheTTL
		}
		if now.Sub(h.writableAt) < ttl {
			return h.writableVal, h.writableHint
		}
	}
	probe, err := os.CreateTemp(filesPath, service.WriteProbePrefix)
	if err != nil {
		h.writablePath, h.writableVal, h.writableAt = filesPath, false, now
		h.writableHint = "资料目录不可写，请将程序移到有写入权限的目录，或检查资料目录权限"
		return false, h.writableHint
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	h.writablePath, h.writableVal, h.writableHint, h.writableAt = filesPath, true, "", now
	return true, ""
}

func (h *SystemHandler) DownloadFile(c *gin.Context) {
	path := c.Query("path")
	if path == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请选择要下载的文件"})
		return
	}
	base, err := filepath.EvalSymlinks(config.Conf.Paths.FilesPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "文件目录暂时不可用"})
		return
	}
	base, _ = filepath.Abs(base)
	requested := path
	if !filepath.IsAbs(path) {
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
		c.JSON(http.StatusNotFound, gin.H{"error": "文件不存在，可能已被移动或清理，请重新上传"})
		return
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只能下载已上传的文件"})
		return
	}
	topLevel, _, _ := strings.Cut(rel, string(os.PathSeparator))
	if strings.HasPrefix(topLevel, ".") {
		c.JSON(http.StatusNotFound, gin.H{"error": "文件暂不可下载"})
		return
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		c.JSON(http.StatusNotFound, gin.H{"error": "文件不存在"})
		return
	}
	c.FileAttachment(resolved, filepath.Base(resolved))
}

func (h *SystemHandler) ClearAllData(c *gin.Context) {
	if !h.broker.TryStart("正在清空已上传文件和搜索数据…") {
		c.JSON(http.StatusConflict, gin.H{"error": service.ErrBusy.Error()})
		return
	}
	if err := service.EnterJob(nil); err != nil {
		h.finishError(c, err)
		return
	}
	defer service.LeaveJob()
	if err := h.searchService.ClearLibrary(); err != nil {
		h.finishError(c, err)
		return
	}
	h.broker.Notify(sse.ProgressUpdate{Step: "finished", Message: "已清空全部数据，可以重新上传压缩包"})
	c.JSON(http.StatusOK, gin.H{"message": "已清空全部数据"})
}

func (h *SystemHandler) finishError(c *gin.Context, err error) {
	log.Printf("管理操作失败：%v", err)
	msg := "操作未完成，请检查文件目录权限和磁盘空间后重试"
	h.broker.Notify(sse.ProgressUpdate{Step: "error", Level: "error", Message: msg})
	c.JSON(http.StatusInternalServerError, gin.H{"error": msg})
}

func (h *SystemHandler) RebuildIndex(c *gin.Context) {
	rebuild := h.fileService.RebuildIndex
	if c.Query("full") == "1" {
		rebuild = h.fileService.RebuildAll
	}
	if err := rebuild(); err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"message": "已开始重新整理，完成前会保留原有搜索数据"})
}

func (h *SystemHandler) ListBatches(c *gin.Context) {
	job := h.broker.Snapshot()
	if job.Running {
		c.JSON(http.StatusOK, gin.H{"running": true, "batches": []service.BatchSummary{}})
		return
	}
	batches, err := h.searchService.ListBatches()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "无法读取已导入批次列表，请稍后重试"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"running": false, "batches": batches})
}

func (h *SystemHandler) DeleteBatch(c *gin.Context) {
	var req struct {
		Name string `json:"name" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请指定要删除的导入批次"})
		return
	}
	if !h.broker.TryStart("正在删除所选导入批次…") {
		c.JSON(http.StatusConflict, gin.H{"error": service.ErrBusy.Error()})
		return
	}
	if err := service.EnterJob(nil); err != nil {
		h.finishError(c, err)
		return
	}
	defer service.LeaveJob()
	if err := h.searchService.DeleteBatch(req.Name); err != nil {
		if errors.Is(err, service.ErrInvalidBatch) || errors.Is(err, service.ErrBatchNotFound) {
			h.broker.Notify(sse.ProgressUpdate{Step: "error", Level: "error", Message: err.Error()})
			code := http.StatusBadRequest
			if errors.Is(err, service.ErrBatchNotFound) {
				code = http.StatusNotFound
			}
			c.JSON(code, gin.H{"error": err.Error()})
			return
		}
		h.finishError(c, err)
		return
	}
	msg := fmt.Sprintf("已删除导入批次「%s」及其索引", req.Name)
	h.broker.Notify(sse.ProgressUpdate{Step: "finished", Message: msg})
	c.JSON(http.StatusOK, gin.H{"message": msg})
}
