package controller

import (
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	v1 "searchExcel/api/v1"
	"searchExcel/internal/service"
)

type UploadController struct{ fileService *service.FileService }

func NewUploadController(fs *service.FileService) *UploadController { return &UploadController{fs} }
func (ctl *UploadController) UploadZipFile(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, service.MaxUploadBytes+(1<<20))
	file, err := c.FormFile("file")
	if c.Request.MultipartForm != nil {
		defer c.Request.MultipartForm.RemoveAll()
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未收到有效文件，请选择不超过 512 MB 的 ZIP 压缩包"})
		return
	}
	if err = ctl.fileService.SaveAndUnzip(file); err != nil {
		log.Printf("上传失败：%v", err)
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrBusy) {
			code = http.StatusConflict
		}
		c.JSON(code, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusAccepted, v1.UploadResponse{Message: "压缩包已接收，正在自动整理，请等待处理完成", FileName: file.Filename})
}
