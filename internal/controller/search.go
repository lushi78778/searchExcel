// internal/controller/search.go
package controller

import (
	"net/http"
	v1 "searchExcel/api/v1"
	"searchExcel/internal/service"

	"github.com/gin-gonic/gin"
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
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body: " + err.Error()})
		return
	}
	serviceResults, totalHits, err := ctl.searcher.SearchByID(req.Query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to execute search"})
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
