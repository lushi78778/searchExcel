package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"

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
	if len(req.Query) > 64000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": service.ErrTooManyQueries.Error()})
		return
	}
	serviceResults, totalHits, err := h.searcher.SearchWithOptions(c.Request.Context(), req.Query, service.SearchOptions{
		IgnoreCase: req.IgnoreCase,
		Contains:   req.Contains,
	})
	if err != nil {
		if errors.Is(err, service.ErrTooManyQueries) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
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
				RowNumber: doc.RowNumber,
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

// ExportXLSX 将搜索结果按原表表头展开列并直接导出为 .xlsx 文件。
func (h *SearchHandler) ExportXLSX(c *gin.Context) {
	var req SearchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入搜索内容，每行一个关键词"})
		return
	}
	if len(req.Query) > 64000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": service.ErrTooManyQueries.Error()})
		return
	}
	results, totalHits, err := h.searcher.SearchWithOptions(c.Request.Context(), req.Query, service.SearchOptions{
		IgnoreCase: req.IgnoreCase,
		Contains:   req.Contains,
	})
	if err != nil {
		if errors.Is(err, service.ErrTooManyQueries) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "导出暂时失败，请稍后重试"})
		return
	}
	if totalHits == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前没有可导出的搜索结果"})
		return
	}

	// 保持用户输入的关键词顺序，并合并不同来源表格的列名。
	var queryOrder []string
	seenQuery := map[string]bool{}
	for _, raw := range strings.Split(req.Query, "\n") {
		q := strings.TrimSpace(raw)
		if q != "" && !seenQuery[q] {
			seenQuery[q] = true
			if len(results[q]) > 0 {
				queryOrder = append(queryOrder, q)
			}
		}
	}

	type columnKey struct {
		header     string
		occurrence int // 无表头时使用原始列号
	}
	// 原始表头和出现序号共同标识数据列，显示名称在出表时分配。
	colIndex := map[columnKey]int{}
	var columns []columnKey
	var lastHeader []string
	var lastWidth int
	var lastCols []int
	rowColumns := func(doc service.SearchResult) []int {
		width := max(len(doc.Header), len(doc.DataRow))
		if lastCols != nil && width == lastWidth && slices.Equal(doc.Header, lastHeader) {
			return lastCols
		}
		indices := make([]int, width)
		used := map[string]int{}
		for i := 0; i < width; i++ {
			base := ""
			if i < len(doc.Header) {
				base = strings.TrimSpace(doc.Header[i])
			}
			key := columnKey{header: base, occurrence: i + 1}
			if base != "" {
				used[base]++
				key.occurrence = used[base]
			}
			index, exists := colIndex[key]
			if !exists {
				index = len(columns)
				colIndex[key] = index
				columns = append(columns, key)
			}
			indices[i] = index
		}
		lastHeader = doc.Header
		lastWidth = width
		lastCols = indices
		return indices
	}

	type exportRow struct {
		query string
		doc   service.SearchResult
		cols  []int
	}
	var allRows []exportRow
	for _, q := range queryOrder {
		for _, doc := range results[q] {
			allRows = append(allRows, exportRow{
				query: q,
				doc:   doc,
				cols:  rowColumns(doc),
			})
		}
	}
	metadataHeaders := []string{"关键词", "文件路径", "工作表", "行号"}
	if len(metadataHeaders)+len(columns) > excelize.MaxColumns {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "结果加上来源信息后超过 Excel 的 16384 列上限，请改用 CSV 导出"})
		return
	}

	f := excelize.NewFile()
	defer f.Close()
	const sheetName = "搜索结果"
	_ = f.SetSheetName("Sheet1", sheetName)
	sw, err := f.NewStreamWriter(sheetName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "无法创建导出工作簿"})
		return
	}

	headerRow := make([]any, 0, len(metadataHeaders)+len(columns))
	occupied := map[string]bool{}
	for _, heading := range metadataHeaders {
		occupied[heading] = true
		headerRow = append(headerRow, heading)
	}
	original := map[string]bool{}
	// 为输入文件中的原始表头预留名称，避免生成的后缀占用这些名称。
	for _, col := range columns {
		if col.header != "" {
			original[col.header] = true
		}
	}
	for _, col := range columns {
		base, number := col.header, col.occurrence
		if base == "" {
			base, number = fmt.Sprintf("第 %d 列", number), 1
		}
		name := base
		if number > 1 {
			name = fmt.Sprintf("%s (%d)", base, number)
		}
		for occupied[name] || (original[name] && !(name == col.header && col.occurrence == 1)) {
			number++
			name = fmt.Sprintf("%s (%d)", base, number)
		}
		occupied[name] = true
		headerRow = append(headerRow, name)
	}
	if err := sw.SetRow("A1", headerRow); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "写入导出表头失败"})
		return
	}

	for idx, entry := range allRows {
		values := make([]any, len(headerRow))
		values[0] = entry.query
		values[1] = entry.doc.FilePath
		values[2] = entry.doc.SheetName
		if entry.doc.RowNumber > 0 {
			values[3] = entry.doc.RowNumber
		} else {
			values[3] = ""
		}
		for i, value := range entry.doc.DataRow {
			values[len(metadataHeaders)+entry.cols[i]] = value
		}
		axis, _ := excelize.CoordinatesToCellName(1, idx+2)
		if err := sw.SetRow(axis, values); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "写入导出内容失败"})
			return
		}
	}
	if err := sw.Flush(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "生成导出文件失败"})
		return
	}

	filename := fmt.Sprintf("搜表结果-%s.xlsx", time.Now().Format("2006-01-02"))
	c.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="search-results.xlsx"; filename*=UTF-8''%s`, url.PathEscape(filename)))
	c.Status(http.StatusOK)
	_ = f.Write(c.Writer)
}
