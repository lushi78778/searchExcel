// api/v1/upload.go
package v1

// UploadResponse 定義了檔案上傳成功後的回應格式
type UploadResponse struct {
	Message  string `json:"message"`
	FileName string `json:"file_name"`
}
