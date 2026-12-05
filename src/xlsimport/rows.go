// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
// SPDX-License-Identifier: MPL-2.0
// 许可范围与来源参见 third_party/xlsimport/NOTICE。
package xlsimport

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strconv"
	"unicode/utf16"

	"github.com/xuri/excelize/v2"
)

// WalkRows 按工作表顺序传递显示值和从 1 开始的原始行号。
// 回调返回后行切片可能被复用，需要长期保存时请复制。
func (b *Workbook) WalkRows(ctx context.Context, visit func(string, int, []string) error) error {
	if len(b.Sheets) == 0 {
		return ErrMalformed
	}
	numbers := xlsNumberFormatter{book: b}
	defer numbers.close()
	usedNames := make(map[string]bool, len(b.Sheets))
	for _, sheet := range b.Sheets {
		name := UniqueSheetName(sheet.Name, usedNames)
		byRow := func(a, b Cell) int { return cmp.Compare(a.Row, b.Row) }
		cells := sheet.Cells
		if !slices.IsSortedFunc(cells, byRow) {
			cells = slices.Clone(cells)
			slices.SortStableFunc(cells, byRow)
		}
		var row []string
		for len(cells) > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			rowIndex := cells[0].Row
			clear(row)
			row = row[:0]
			for len(cells) > 0 && cells[0].Row == rowIndex {
				cell := cells[0]
				cells = cells[1:]
				if cell.Column < 0 || cell.Column >= excelize.MaxColumns || rowIndex < 0 || rowIndex >= excelize.TotalRows {
					continue
				}
				var value string
				switch cell.Kind {
				case Text, Error:
					value = xlsDisplayText(cell.Text)
					if value == "" && cell.Kind == Text {
						continue
					}
				case Boolean:
					value = "FALSE"
					if cell.Bool {
						value = "TRUE"
					}
				case Number:
					var err error
					value, err = numbers.display(cell)
					if err != nil {
						return err
					}
				default:
					continue
				}
				if needed := cell.Column + 1 - len(row); needed > 0 {
					row = append(row, make([]string, needed)...)
				}
				row[cell.Column] = value
			}
			for len(row) > 0 && row[len(row)-1] == "" {
				row = row[:len(row)-1]
			}
			if len(row) > 0 {
				if err := visit(name, rowIndex+1, row); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func xlsDisplayText(text string) string {
	text = sanitizeXMLText(text)
	if len(text) <= excelize.TotalCellChars {
		return text
	}
	units := 0
	for offset, r := range text {
		units += utf16.RuneLen(r)
		if units > excelize.TotalCellChars {
			return text[:offset]
		}
	}
	return text
}

const xlsNumberCacheLimit = 512

type xlsNumberCacheKey struct {
	format uint16
	bits   uint64
}

// 使用 Excelize 的单个临时单元格复用数值显示规则，格式化过程在内存中完成。
type xlsNumberFormatter struct {
	book                *Workbook
	regular, early      *excelize.File
	styles, earlyStyles map[uint16]int
	lastStyle           int
	hasLastStyle        bool
	cache               map[xlsNumberCacheKey]string
}

func (f *xlsNumberFormatter) close() {
	if f.regular != nil {
		f.regular.Close()
	}
	if f.early != nil {
		f.early.Close()
	}
}

func (f *xlsNumberFormatter) display(cell Cell) (string, error) {
	const sheet, axis = "Sheet1", "A1"
	if cell.Format == 0 && math.Abs(cell.Number) < 1e15 && math.Trunc(cell.Number) == cell.Number {
		if cell.Number == 0 {
			return "0", nil
		}
		return strconv.FormatFloat(cell.Number, 'f', -1, 64), nil
	}
	num := cell.Number
	if num == 0 {
		num = 0
	}
	cacheKey := xlsNumberCacheKey{format: cell.Format, bits: math.Float64bits(num)}
	if cached, ok := f.cache[cacheKey]; ok {
		return cached, nil
	}
	store := func(value string) string {
		if f.cache == nil {
			f.cache = make(map[xlsNumberCacheKey]string, 64)
		}
		if len(f.cache) < xlsNumberCacheLimit {
			f.cache[cacheKey] = value
		}
		return value
	}
	if f.book.Date1904 && num >= 0 && num < 62 {
		if f.earlyStyles == nil {
			f.earlyStyles = make(map[uint16]int)
		}
		style, checked := f.earlyStyles[cell.Format]
		if !checked {
			if f.book.calendarFormat(cell.Format) {
				if f.early == nil {
					f.early = excelize.NewFile()
				}
				style = f.book.createStyle(f.early, cell.Format)
			}
			f.earlyStyles[cell.Format] = style
		}
		if style != 0 {
			value, err := formatEarly1904Date(f.early, num, style)
			if err != nil {
				return "", err
			}
			return store(value), nil
		}
	}
	if f.regular == nil {
		f.regular = excelize.NewFile()
		f.styles = map[uint16]int{0: 0}
		if err := f.regular.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &f.book.Date1904}); err != nil {
			return "", err
		}
	}
	style, ok := f.styles[cell.Format]
	if !ok {
		style = f.book.createStyle(f.regular, cell.Format)
		f.styles[cell.Format] = style
	}
	if err := f.regular.SetCellFloat(sheet, axis, num, -1, 64); err != nil {
		return "", err
	}
	if !f.hasLastStyle || style != f.lastStyle {
		if err := f.regular.SetCellStyle(sheet, axis, axis, style); err != nil {
			return "", err
		}
		f.lastStyle = style
		f.hasLastStyle = true
	}
	value, err := f.regular.GetCellValue(sheet, axis)
	if err != nil {
		return "", err
	}
	return store(value), nil
}
