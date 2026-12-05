// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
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

// WalkRows visits displayed rows in worksheet order, with one-based row numbers.
// The row slice may be reused after the visitor returns.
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

// Reuse Excelize's display semantics with a single scratch cell. No full XLSX
// workbook is built, and no archive is written or read back.
type xlsNumberFormatter struct {
	book                *Workbook
	regular, early      *excelize.File
	styles, earlyStyles map[uint16]int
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
	if f.book.Date1904 && cell.Number >= 0 && cell.Number < 62 {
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
			return formatEarly1904Date(f.early, cell.Number, style)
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
	if err := f.regular.SetCellFloat(sheet, axis, cell.Number, -1, 64); err != nil {
		return "", err
	}
	if err := f.regular.SetCellStyle(sheet, axis, axis, style); err != nil {
		return "", err
	}
	return f.regular.GetCellValue(sheet, axis)
}
