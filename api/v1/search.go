// api/v1/search.go
package v1

// SearchRequest 定義了搜尋請求的格式
type SearchRequest struct {
	Query string `json:"query" binding:"required"`
}

// SearchResultItem 定義了單條搜尋結果的格式
type SearchResultItem struct {
	FilePath  string   `json:"file_path"`
	SheetName string   `json:"sheet_name"`
	Header    []string `json:"header"`
	DataRow   []string `json:"data_row"`
}

// SearchResponse 定義了搜尋回應的格式
type SearchResponse struct {
	TotalHits uint64                        `json:"total_hits"`
	Results   map[string][]SearchResultItem `json:"results"`
}
