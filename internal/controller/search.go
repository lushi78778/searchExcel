package controller

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	v1 "searchExcel/api/v1"
	"searchExcel/internal/service"
)

type SearchController struct {
	searcher *service.SearcherService
}

func NewSearchController(ss *service.SearcherService) *SearchController {
	return &SearchController{
		searcher: ss,
	}
}

func (ctl *SearchController) Search(c *gin.Context) {
	var req v1.SearchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入搜索内容，每行一个关键词"})
		return
	}
	if len(req.Query) > 64000 || len(strings.Split(req.Query, "\n")) > 100 {
		c.JSON(400, gin.H{"error": "一次最多搜索 100 行关键词，请分批查询"})
		return
	}
	serviceResults, totalHits, err := ctl.searcher.SearchByID(req.Query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "搜索暂时失败，请稍后重试"})
		return
	}
	apiResults := make(map[string][]v1.SearchResultItem)
	for query, docs := range serviceResults {
		items := make([]v1.SearchResultItem, 0, len(docs))
		for _, doc := range docs {
			items = append(items, v1.SearchResultItem{
				FilePath:  doc.FilePath,
				SheetName: doc.SheetName,
				Header:    doc.Header,
				DataRow:   doc.DataRow,
			})
		}
		apiResults[query] = items
	}
	response := v1.SearchResponse{
		TotalHits: totalHits,
		Results:   apiResults,
	}
	c.JSON(http.StatusOK, response)
}
