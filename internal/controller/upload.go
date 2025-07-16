package controller

import (
	"fmt"
	"net/http"
	v1 "searchExcel/api/v1"
	"searchExcel/internal/service"

	"github.com/gin-gonic/gin"
)

// UploadController 處理 ZIP 上傳
type UploadController struct {
	fileService *service.FileService
}

func NewUploadController(fs *service.FileService) *UploadController {
	return &UploadController{
		fileService: fs,
	}
}

func (ctl *UploadController) UploadZipFile(c *gin.Context) {
	file, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No file is received"})
		return
	}
	if err := ctl.fileService.SaveAndUnzip(file); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("Failed to process file: %v", err)})
		return
	}
	response := v1.UploadResponse{
		Message:  "File uploaded and unzipped successfully.",
		FileName: file.Filename,
	}
	c.JSON(http.StatusOK, response)
}
