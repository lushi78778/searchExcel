package handler

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/lushi78778/searchExcel/src/service"
)

type SearchHandler struct {
	searcher *service.SearcherService
}

func NewSearchHandler(ss *service.SearcherService) *SearchHandler {
	return &SearchHandler{searcher: ss}
}

func (h *SearchHandler) Search(c *gin.Context) {
	var req SearchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入搜索内容，每行一个关键词"})
		return
	}
	if len(req.Query) > 64000 || len(strings.Split(req.Query, "\n")) > 100 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "一次最多搜索 100 行关键词，请分批查询"})
		return
	}
	serviceResults, totalHits, err := h.searcher.SearchByID(req.Query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "搜索暂时失败，请稍后重试"})
		return
	}
	apiResults := make(map[string][]SearchResultItem, len(serviceResults))
	for query, docs := range serviceResults {
		items := make([]SearchResultItem, 0, len(docs))
		for _, doc := range docs {
			items = append(items, SearchResultItem{
				FilePath:  doc.FilePath,
				SheetName: doc.SheetName,
				Header:    doc.Header,
				DataRow:   doc.DataRow,
			})
		}
		apiResults[query] = items
	}
	c.JSON(http.StatusOK, SearchResponse{
		TotalHits: totalHits,
		Results:   apiResults,
	})
}
