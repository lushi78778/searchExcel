package v1

// UploadResponse 返回压缩包接收结果，整理进度由状态接口提供。
type UploadResponse struct {
	Message  string `json:"message"`
	FileName string `json:"file_name"`
}
