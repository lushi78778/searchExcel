// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
// SPDX-License-Identifier: MPL-2.0
// 许可范围与来源参见 third_party/xlsimport/NOTICE。
//
// 对齐 LibreOffice Calc 对 .xls 扩展名下常见非 OLE 格式（OOXML ZIP、Excel 2003 XML、HTML 表格）的自动识别与导入。
package xlsimport

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"golang.org/x/net/html"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

func readAlternateXLS(ctx context.Context, f *os.File) (*Workbook, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStreamBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxStreamBytes {
		return nil, ErrLimit
	}
	// 1. OOXML (.xlsx) 被改后缀为 .xls（ZIP 魔数 PK\x03\x04）。
	if len(raw) >= 4 && raw[0] == 0x50 && raw[1] == 0x4b && raw[2] == 0x03 && raw[3] == 0x04 {
		return readDisguisedXLSX(ctx, raw)
	}
	text := decodeTextBytes(raw)
	head := strings.ToLower(strings.TrimSpace(text[:min(len(text), 16384)]))
	if !strings.HasPrefix(head, "<") {
		return nil, fmt.Errorf("%w：需要有效的 XLS 表格文件", ErrUnsupported)
	}
	// 2. Excel 2003 XML (SpreadsheetML)。
	if (strings.Contains(head, "<workbook") || strings.Contains(head, ":workbook")) &&
		(strings.Contains(head, "urn:schemas-microsoft-com:office:spreadsheet") || strings.Contains(head, "<worksheet") || strings.Contains(head, ":worksheet")) {
		return readSpreadsheetML(ctx, text)
	}
	// 3. Web 系统导出的 HTML <table> 伪装 .xls。
	if strings.Contains(head, "<table") || strings.Contains(text, "<table") || strings.Contains(text, "<TABLE") {
		return readHTMLTables(ctx, text)
	}
	return nil, fmt.Errorf("%w：需要有效的 XLS 表格文件", ErrUnsupported)
}

func decodeTextBytes(raw []byte) string {
	switch {
	case bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}):
		raw = raw[3:]
	case bytes.HasPrefix(raw, []byte{0xff, 0xfe}):
		if out, err := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewDecoder().Bytes(raw[2:]); err == nil {
			return string(out)
		}
	case bytes.HasPrefix(raw, []byte{0xfe, 0xff}):
		if out, err := unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM).NewDecoder().Bytes(raw[2:]); err == nil {
			return string(out)
		}
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	if out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw); err == nil {
		return string(out)
	}
	return string(raw)
}

func readDisguisedXLSX(ctx context.Context, raw []byte) (*Workbook, error) {
	xf, err := excelize.OpenReader(bytes.NewReader(raw), excelize.Options{
		UnzipSizeLimit:    maxStreamBytes,
		UnzipXMLSizeLimit: 8 << 20,
	})
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrMalformed, err)
	}
	defer xf.Close()
	book := &Workbook{Formats: map[uint16]string{}}
	totalCells := 0
	for _, sheetName := range xf.GetSheetList() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := xf.Rows(sheetName)
		if err != nil {
			return nil, err
		}
		sheet := Sheet{Name: sheetName}
		rowIdx := 0
		for rows.Next() {
			if err := ctx.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			cols, colErr := rows.Columns()
			if colErr != nil {
				rows.Close()
				return nil, colErr
			}
			for colIdx, val := range cols {
				if val == "" {
					continue
				}
				totalCells++
				if totalCells > maxCells {
					rows.Close()
					return nil, ErrLimit
				}
				sheet.Cells = append(sheet.Cells, Cell{
					Row:    rowIdx,
					Column: colIdx,
					Kind:   Text,
					Text:   val,
				})
			}
			rowIdx++
		}
		rowErr := rows.Error()
		rows.Close()
		if rowErr != nil {
			return nil, rowErr
		}
		book.Sheets = append(book.Sheets, sheet)
		if len(book.Sheets) > 256 {
			return nil, ErrLimit
		}
	}
	if len(book.Sheets) == 0 {
		return nil, ErrMalformed
	}
	return book, nil
}

func readSpreadsheetML(ctx context.Context, text string) (*Workbook, error) {
	dec := xml.NewDecoder(strings.NewReader(text))
	dec.Strict = false
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) {
		return input, nil
	}

	book := &Workbook{Formats: map[uint16]string{}}
	totalCells := 0
	var curSheet *Sheet
	var occupied map[[2]int]bool
	inTable := false
	rowIdx := -1
	colIdx := 0
	mergeAcross := 0
	mergeDown := 0
	inCell := false
	inData := false
	dataType := ""
	var dataBuf strings.Builder

	attrVal := func(attrs []xml.Attr, local string) string {
		for _, a := range attrs {
			if strings.EqualFold(a.Name.Local, local) {
				return a.Value
			}
		}
		return ""
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w：%v", ErrMalformed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "worksheet":
				name := attrVal(t.Attr, "name")
				if name == "" {
					name = fmt.Sprintf("Sheet%d", len(book.Sheets)+1)
				}
				book.Sheets = append(book.Sheets, Sheet{Name: name})
				if len(book.Sheets) > 256 {
					return nil, ErrLimit
				}
				curSheet = &book.Sheets[len(book.Sheets)-1]
				occupied = map[[2]int]bool{}
				inTable = false
			case "table":
				if curSheet != nil {
					inTable = true
					rowIdx = -1
				}
			case "row":
				if inTable {
					if idxStr := attrVal(t.Attr, "index"); idxStr != "" {
						if idx, e := strconv.Atoi(idxStr); e == nil && idx > 0 {
							rowIdx = idx - 1
						} else {
							rowIdx++
						}
					} else {
						rowIdx++
					}
					colIdx = 0
				}
			case "cell":
				if inTable && rowIdx >= 0 {
					if idxStr := attrVal(t.Attr, "index"); idxStr != "" {
						if idx, e := strconv.Atoi(idxStr); e == nil && idx > 0 {
							colIdx = idx - 1
						}
					}
					for occupied[[2]int{rowIdx, colIdx}] {
						colIdx++
					}
					mergeAcross, _ = strconv.Atoi(attrVal(t.Attr, "mergeacross"))
					mergeDown, _ = strconv.Atoi(attrVal(t.Attr, "mergedown"))
					mergeAcross = max(0, min(mergeAcross, 16384))
					mergeDown = max(0, min(mergeDown, 65536))
					for dr := 0; dr <= mergeDown; dr++ {
						for dc := 0; dc <= mergeAcross; dc++ {
							if dr == 0 && dc == 0 {
								continue
							}
							occupied[[2]int{rowIdx + dr, colIdx + dc}] = true
						}
					}
					inCell = true
					dataBuf.Reset()
					dataType = ""
				}
			case "data":
				if inCell {
					inData = true
					dataType = strings.ToLower(attrVal(t.Attr, "type"))
					dataBuf.Reset()
				}
			}
		case xml.CharData:
			if inData {
				dataBuf.Write(t)
			}
		case xml.EndElement:
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "data":
				inData = false
			case "cell":
				if inCell && curSheet != nil {
					val := formatSpreadsheetMLData(dataBuf.String(), dataType)
					if val != "" && rowIdx < 1048576 && colIdx < 16384 {
						totalCells++
						if totalCells > maxCells {
							return nil, ErrLimit
						}
						curSheet.Cells = append(curSheet.Cells, Cell{
							Row:    rowIdx,
							Column: colIdx,
							Kind:   Text,
							Text:   val,
						})
					}
					colIdx += 1 + mergeAcross
					inCell = false
				}
			case "table":
				inTable = false
			case "worksheet":
				curSheet = nil
				occupied = nil
			}
		}
	}
	if len(book.Sheets) == 0 {
		return nil, ErrMalformed
	}
	return book, nil
}

func formatSpreadsheetMLData(val, dataType string) string {
	switch dataType {
	case "boolean":
		if strings.TrimSpace(val) == "1" || strings.EqualFold(strings.TrimSpace(val), "true") {
			return "TRUE"
		}
		return "FALSE"
	case "datetime":
		s := strings.TrimSpace(val)
		s = strings.TrimSuffix(s, ".000")
		if strings.HasSuffix(s, "T00:00:00") {
			return strings.TrimSuffix(s, "T00:00:00")
		}
		return strings.Replace(s, "T", " ", 1)
	default:
		return val
	}
}

func readHTMLTables(ctx context.Context, text string) (*Workbook, error) {
	doc, err := html.Parse(strings.NewReader(text))
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrMalformed, err)
	}
	var tables []*html.Node
	var findTables func(*html.Node)
	findTables = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "table" {
			// 只收集叶子数据表或直接含行的表；若外层只是布局 table 且内嵌子 table，优先深入或按顶层展开。
			if !hasDirectCells(n) && hasDescendantTable(n) {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					findTables(c)
				}
				return
			}
			tables = append(tables, n)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findTables(c)
		}
	}
	findTables(doc)
	if len(tables) == 0 {
		return nil, fmt.Errorf("%w：HTML 中未找到表格", ErrMalformed)
	}

	// 对齐 LibreOffice Calc HTML 导入：所有表格行顺序排入单张工作表 Sheet1。
	sheet := Sheet{Name: "Sheet1"}
	totalCells := 0
	globalRow := 0

	for _, tbl := range tables {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		occupied := map[[2]int]bool{}
		var rows []*html.Node
		collectTableRows(tbl, &rows)
		localRow := 0
		for _, tr := range rows {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			col := 0
			for td := tr.FirstChild; td != nil; td = td.NextSibling {
				if td.Type != html.ElementNode || (td.Data != "td" && td.Data != "th") {
					continue
				}
				for occupied[[2]int{localRow, col}] {
					col++
				}
				colSpan := parseSpanAttr(td, "colspan")
				rowSpan := parseSpanAttr(td, "rowspan")
				for dr := 0; dr < rowSpan; dr++ {
					for dc := 0; dc < colSpan; dc++ {
						if dr == 0 && dc == 0 {
							continue
						}
						occupied[[2]int{localRow + dr, col + dc}] = true
					}
				}
				val := strings.TrimSpace(extractHTMLCellText(td))
				if val != "" && globalRow+localRow < 1048576 && col < 16384 {
					totalCells++
					if totalCells > maxCells {
						return nil, ErrLimit
					}
					sheet.Cells = append(sheet.Cells, Cell{
						Row:    globalRow + localRow,
						Column: col,
						Kind:   Text,
						Text:   val,
					})
				}
				col += colSpan
			}
			localRow++
		}
		globalRow += localRow
	}
	return &Workbook{
		Sheets:  []Sheet{sheet},
		Formats: map[uint16]string{},
	}, nil
}

func hasDescendantTable(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.Data == "table" {
			return true
		}
		if hasDescendantTable(c) {
			return true
		}
	}
	return false
}

func hasDirectCells(tbl *html.Node) bool {
	var rows []*html.Node
	collectTableRows(tbl, &rows)
	for _, tr := range rows {
		for c := tr.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && (c.Data == "td" || c.Data == "th") {
				// 检查该单元格内是否只是包裹了另一个子 table。
				if !hasDescendantTable(c) {
					return true
				}
			}
		}
	}
	return false
}

func collectTableRows(n *html.Node, out *[]*html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		switch c.Data {
		case "tr":
			*out = append(*out, c)
		case "thead", "tbody", "tfoot":
			collectTableRows(c, out)
		}
	}
}

func parseSpanAttr(n *html.Node, key string) int {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			if v, err := strconv.Atoi(strings.TrimSpace(a.Val)); err == nil && v > 0 {
				return min(v, 4096)
			}
		}
	}
	return 1
}

func extractHTMLCellText(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		switch cur.Type {
		case html.TextNode:
			// 将 HTML 源码换行与连续空白视同普通空格（保留不间断空格 \u00a0 转普通空格后 trim）。
			text := strings.ReplaceAll(cur.Data, "\u00a0", " ")
			sb.WriteString(text)
		case html.ElementNode:
			switch cur.Data {
			case "script", "style":
				return
			case "br":
				sb.WriteByte('\n')
				return
			case "p", "div":
				if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") {
					sb.WriteByte('\n')
				}
			}
			for c := cur.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
	}
	walk(n)
	lines := strings.Split(sb.String(), "\n")
	for i, line := range lines {
		lines[i] = strings.Join(strings.Fields(line), " ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
