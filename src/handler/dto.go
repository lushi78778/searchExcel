package handler

// UploadResponse 返回压缩包接收结果，整理进度由状态接口提供。
type UploadResponse struct {
	Message  string `json:"message"`
	FileName string `json:"file_name"`
}

// SearchRequest 接收按行分隔的精确搜索关键词。
type SearchRequest struct {
	Query string `json:"query" binding:"required"`
}

// SearchResultItem 包含命中行、表头、工作表和文件路径。
type SearchResultItem struct {
	FilePath  string   `json:"file_path"`
	SheetName string   `json:"sheet_name"`
	RowNumber int      `json:"row_number,omitempty"`
	Header    []string `json:"header"`
	DataRow   []string `json:"data_row"`
}

// SearchResponse 按关键词分组返回命中结果。
type SearchResponse struct {
	TotalHits uint64                        `json:"total_hits"`
	Results   map[string][]SearchResultItem `json:"results"`
}
