// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
// SPDX-License-Identifier: MPL-2.0
// 许可范围与来源参见 third_party/xlsimport/NOTICE。
package xlsimport

import (
	"context"
	"fmt"
	"os"

	"github.com/xuri/excelize/v2"
)

type Difference struct {
	Sheet  string `json:"sheet"`
	Row    int    `json:"row,omitempty"`
	Column int    `json:"column,omitempty"`
	Reason string `json:"reason"`
}
type Comparison struct {
	Matched         bool         `json:"matched"`
	ComparedCells   int          `json:"compared_cells"`
	DifferenceCount int          `json:"difference_count"`
	Differences     []Difference `json:"differences,omitempty"`
}

// CompareXLSX 按显示值与坐标对照，不把表格内容写入报告。
// 只记录前 100 个差异位置，但统计全部差异，防止报告无限增长。
func CompareXLSX(ctx context.Context, actual, reference string) (Comparison, error) {
	result := Comparison{Matched: true}
	open := func(path string) (*excelize.File, error) {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if info.Size() > maxStreamBytes {
			return nil, ErrLimit
		}
		return excelize.OpenFile(path, excelize.Options{UnzipSizeLimit: maxStreamBytes, UnzipXMLSizeLimit: 8 << 20})
	}
	a, err := open(actual)
	if err != nil {
		return result, err
	}
	defer a.Close()
	b, err := open(reference)
	if err != nil {
		return result, err
	}
	defer b.Close()
	diff := func(sheet string, row, col int, reason string) {
		result.Matched = false
		result.DifferenceCount++
		if len(result.Differences) < 100 {
			result.Differences = append(result.Differences, Difference{sheet, row, col, reason})
		}
	}
	as, bs := a.GetSheetList(), b.GetSheetList()
	if len(as) != len(bs) {
		diff("", 0, 0, "工作表数量不同")
	}
	for i := 0; i < max(len(as), len(bs)); i++ {
		if i >= len(as) {
			diff(bs[i], 0, 0, "缺少参考工作表")
			continue
		}
		if i >= len(bs) {
			diff(as[i], 0, 0, "多出工作表")
			continue
		}
		if as[i] != bs[i] {
			diff(as[i], 0, 0, "工作表名称或顺序不同")
			continue
		}
		if err = compareSheet(ctx, a, b, as[i], &result, diff); err != nil {
			return result, err
		}
	}
	return result, nil
}
func compareSheet(ctx context.Context, a, b *excelize.File, name string, result *Comparison, diff func(string, int, int, string)) error {
	ar, err := a.Rows(name)
	if err != nil {
		return err
	}
	defer ar.Close()
	br, err := b.Rows(name)
	if err != nil {
		return err
	}
	defer br.Close()
	for row := 1; ; row++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		an, bn := ar.Next(), br.Next()
		if !an && !bn {
			break
		}
		var ac, bc []string
		if an {
			ac, err = ar.Columns()
			if err != nil {
				return err
			}
		}
		if bn {
			bc, err = br.Columns()
			if err != nil {
				return err
			}
		}
		for col := 0; col < max(len(ac), len(bc)); col++ {
			result.ComparedCells++
			if result.ComparedCells > maxCells {
				return fmt.Errorf("%w：对照单元格过多", ErrLimit)
			}
			av, bv := "", ""
			if col < len(ac) {
				av = ac[col]
			}
			if col < len(bc) {
				bv = bc[col]
			}
			if av != bv {
				diff(name, row, col+1, "显示值不同")
			}
		}
	}
	if err = ar.Error(); err != nil {
		return err
	}
	return br.Error()
}
