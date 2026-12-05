// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
package xlsimport_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/lushi78778/searchExcel/src/xlsimport"
)

func fixture(t *testing.T) string { return namedFixture(t, "compat.b64") }
func namedFixture(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "..", "testdata", "xls", name))
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(text)), ""))
	if err != nil {
		t.Fatal(err)
	}
	r, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "中文样本.xls")
	if err = os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCompatibilityFixture(t *testing.T) {
	book, err := xlsimport.ReadFile(context.Background(), fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Sheets) != 2 || book.Sheets[1].Name != "第二张表" {
		t.Fatalf("工作表丢失：%+v", book.Sheets)
	}
	f, err := book.BuildXLSX(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	raw, _ := os.ReadFile(filepath.Join("..", "..", "testdata", "xls", "expected.json"))
	expected := map[string]string{}
	if err = json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	expected["长字符串"] = strings.Repeat("长文本汉字", 2000)
	rows, err := f.GetRows("类型样本")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if len(row) < 2 {
			continue
		}
		want, ok := expected[row[0]]
		if !ok {
			continue
		}
		seen[row[0]] = true
		if row[1] != want {
			t.Errorf("%s：期望 %q，实际 %q", row[0], truncate(want), truncate(row[1]))
		}
	}
	if len(seen) != 13 {
		t.Fatalf("只验证到 %d 项", len(seen))
	}
	if v, _ := f.GetCellValue("第二张表", "D5"); v != "稀疏坐标" {
		t.Fatalf("稀疏行列错位：%q", v)
	}
	if v, _ := f.GetCellValue("类型样本", "B18"); v != "合并内容" {
		t.Fatalf("合并单元格起点丢失：%q", v)
	}
	output := filepath.Join(t.TempDir(), "safe.xlsx")
	if err = book.WriteXLSX(context.Background(), output); err != nil {
		t.Fatal(err)
	}
	read, err := excelize.OpenFile(output)
	if err != nil {
		t.Fatal(err)
	}
	_ = read.Close()
	if err = book.WriteXLSX(context.Background(), output); !errors.Is(err, os.ErrExist) {
		t.Fatalf("覆盖现有文件：%v", err)
	}
}

func TestDirectRowsMatchXLSXDisplayValues(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, book *xlsimport.Workbook) {
		t.Helper()
		converted := filepath.Join(t.TempDir(), "reference.xlsx")
		if err := book.WriteXLSX(ctx, converted); err != nil {
			t.Fatal(err)
		}
		file, err := excelize.OpenFile(converted)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		want := map[string]map[int][]string{}
		for _, name := range file.GetSheetList() {
			rows, err := file.GetRows(name)
			if err != nil {
				t.Fatal(err)
			}
			want[name] = map[int][]string{}
			for i, row := range rows {
				if len(row) != 0 {
					want[name][i+1] = row
				}
			}
		}
		if err := book.WalkRows(ctx, func(sheet string, n int, row []string) error {
			expected := want[sheet][n]
			if !slices.Equal(row, expected) {
				return fmt.Errorf("%s row %d: got %s want %s", sheet, n, truncate(fmt.Sprint(row)), truncate(fmt.Sprint(expected)))
			}
			delete(want[sheet], n)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for name, left := range want {
			if len(left) != 0 {
				t.Fatalf("%s lost %d rows", name, len(left))
			}
		}
	}
	for _, name := range []string{"compat.b64", "cached.b64", "default-password.b64"} {
		t.Run(name, func(t *testing.T) {
			book, err := xlsimport.ReadFile(ctx, namedFixture(t, name))
			if err != nil {
				t.Fatal(err)
			}
			check(t, book)
		})
	}
	t.Run("sparse and 1904 dates", func(t *testing.T) {
		check(t, &xlsimport.Workbook{
			Date1904: true,
			Formats:  map[uint16]string{140: "yyyy-mm-dd hh:mm:ss"},
			Sheets: []xlsimport.Sheet{{Name: "格式", Cells: []xlsimport.Cell{
				{Row: 7, Column: 3, Kind: xlsimport.Number, Format: 140, Number: 500.5},
				{Row: 1, Column: 0, Kind: xlsimport.Number, Format: 140, Number: 1.5},
				{Row: 1, Column: 2, Kind: xlsimport.Number, Number: 123456789012345.67},
				{Row: 1, Column: 3, Kind: xlsimport.Boolean, Bool: true},
				{Row: 1, Column: 4, Kind: xlsimport.Text, Text: "多行\r\n值\x01"},
				{Row: 3, Column: 0, Kind: xlsimport.Number, Format: 2, Number: 1.125},
				{Row: 4, Column: 0, Kind: xlsimport.Number, Number: 1.125},
			}}},
		})
	})
}

func truncate(s string) string {
	if len(s) > 100 {
		return s[:100] + "…"
	}
	return s
}

func le16(v uint16) []byte { b := make([]byte, 2); binary.LittleEndian.PutUint16(b, v); return b }
func rec(id uint16, data []byte) []byte {
	b := append(le16(id), le16(uint16(len(data)))...)
	return append(b, data...)
}

func globals(cells []byte, extras ...[]byte) []byte {
	bof := rec(0x0809, append(le16(0x0600), le16(5)...))
	xf := rec(0x00e0, make([]byte, 20))
	end := rec(0x000a, nil)
	bound := []byte{0, 0, 0, 0, 0, 0, 1, 0, 'S'}
	extra := bytes.Join(extras, nil)
	offset := len(bof) + len(xf) + 4 + len(bound) + len(extra) + len(end)
	binary.LittleEndian.PutUint32(bound, uint32(offset))
	return bytes.Join([][]byte{bof, xf, rec(0x0085, bound), extra, end, rec(0x0809, append(le16(0x0600), le16(0x10)...)), cells, end}, nil)
}

func TestCachedFormulaAndRK(t *testing.T) {
	formula := make([]byte, 22)
	binary.LittleEndian.PutUint64(formula[6:], math.Float64bits(3))
	rk := make([]byte, 10)
	binary.LittleEndian.PutUint16(rk[2:], 1)
	binary.LittleEndian.PutUint32(rk[6:], uint32(12345<<2)|3)
	book, err := xlsimport.ReadBIFF(context.Background(), globals(append(rec(6, formula), rec(0x027e, rk)...)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := book.BuildXLSX(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if v, _ := f.GetCellValue("S", "A1"); v != "3" {
		t.Fatalf("公式缓存错误：%s", v)
	}
	if v, _ := f.GetCellValue("S", "B1"); v != "123.45" {
		t.Fatalf("RK 解码错误：%s", v)
	}
	negative := int32(-123) << 2
	if xlsimport.DecodeRK(uint32(negative)|2) != -123 {
		t.Fatal("有符号 RK 解码错误")
	}
}

func TestUnicodeContinuationChangesWidth(t *testing.T) {
	prefix := make([]byte, 8)
	binary.LittleEndian.PutUint32(prefix, 2)
	binary.LittleEndian.PutUint32(prefix[4:], 2)
	first := append(prefix, 6, 0, 0, 'A', 'B')
	second := []byte{1, 0x2d, 0x4e, 0x87, 0x65}
	third := []byte{0, 'C', 'D', 1, 0, 1, 0xed, 0x7e}
	got, err := xlsimport.ParseSST([][]byte{first, second, third})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "AB中文CD" || got[1] != "续" {
		t.Fatalf("续段编码切换错误：%q", got)
	}
}

func TestMetadataContinuationDoesNotConsumeEncodingFlag(t *testing.T) {
	got, err := xlsimport.ReadUnicodeSegments([][]byte{{1, 0, 8, 1, 0, 'X', 0}, {0, 0, 0, 1, 0, 0, 'Y'}}, 2)
	if err != nil || len(got) != 2 || got[0] != "X" || got[1] != "Y" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestStrictInputAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := xlsimport.ReadBIFF(ctx, globals(nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("未响应取消：%v", err)
	}
	if _, err := xlsimport.ReadFile(ctx, "ignored"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := xlsimport.ReadBIFF(context.Background(), globals(nil, rec(0x002f, []byte{0, 0}))); !errors.Is(err, xlsimport.ErrUnsupported) {
		t.Fatalf("未拒绝加密：%v", err)
	}
	bad := globals(nil)
	bad[4] = 0
	bad[5] = 4
	if _, err := xlsimport.ReadBIFF(context.Background(), bad); !errors.Is(err, xlsimport.ErrUnsupported) {
		t.Fatalf("未拒绝未知 BIFF 版本：%v", err)
	}
	if _, err := xlsimport.SplitRecords([]byte{3, 2, 9, 0, 1}); err == nil {
		t.Fatal("未拒绝截断记录")
	}
	if _, err := xlsimport.ParseSST([][]byte{{0, 0, 0, 0, 255, 255, 255, 127}}); !errors.Is(err, xlsimport.ErrLimit) {
		t.Fatal(err)
	}
	malformed := filepath.Join(t.TempDir(), "bad.xls")
	_ = os.WriteFile(malformed, bytes.Repeat([]byte("x"), 512), 0644)
	if _, err := xlsimport.ReadFile(context.Background(), malformed); !errors.Is(err, xlsimport.ErrUnsupported) {
		t.Fatal(err)
	}
}

func FuzzRecordStream(f *testing.F) {
	f.Add(globals(nil))
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte("bad"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			t.Skip()
		}
		_, _ = xlsimport.ReadBIFF(context.Background(), data)
	})
}

func TestCachedFixtureAndComparison(t *testing.T) {
	ctx := context.Background()
	book, err := xlsimport.ReadFile(ctx, namedFixture(t, "cached.b64"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "converted.xlsx")
	if err = book.WriteXLSX(ctx, path); err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := f.GetCellValue("类型样本", "B15"); v != "3" {
		t.Fatalf("缓存值错误：%s", v)
	}
	same, err := xlsimport.CompareXLSX(ctx, path, path)
	if err != nil || !same.Matched {
		t.Fatalf("相同文件不一致：%+v %v", same, err)
	}
	_ = f.SetCellStr("类型样本", "B2", "different")
	reference := filepath.Join(t.TempDir(), "reference.xlsx")
	out, err := os.Create(reference)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Write(out); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	_ = out.Close()
	_ = f.Close()
	result, err := xlsimport.CompareXLSX(ctx, path, reference)
	if err != nil {
		t.Fatal(err)
	}
	if result.Matched || result.DifferenceCount != 1 || result.Differences[0].Row != 2 || result.Differences[0].Column != 2 {
		t.Fatalf("差异定位错误：%+v", result)
	}
}

func TestFormulaCacheTypesAndDateSystem(t *testing.T) {
	formula := func(col uint16, kind, value byte) []byte {
		b := make([]byte, 22)
		binary.LittleEndian.PutUint16(b[2:], col)
		b[6], b[8], b[12], b[13] = kind, value, 255, 255
		return rec(6, b)
	}
	cells := formula(0, 0, 0)
	cells = append(cells, rec(0x0207, []byte{2, 0, 1, 0x2d, 0x4e, 0x87, 0x65})...)
	cells = append(cells, formula(1, 1, 1)...)
	cells = append(cells, formula(2, 2, 7)...)
	book, err := xlsimport.ReadBIFF(context.Background(), globals(cells, rec(0x0022, []byte{1, 0})))
	if err != nil {
		t.Fatal(err)
	}
	book.Sheets[0].Cells = append(book.Sheets[0].Cells, xlsimport.Cell{Column: 3, Kind: xlsimport.Number, Number: 1, Format: 14})
	book.Formats[164] = "yyyy-mm-dd hh:mm"
	book.Sheets[0].Cells = append(book.Sheets[0].Cells,
		xlsimport.Cell{Column: 4, Kind: xlsimport.Number, Number: 59.5, Format: 164},
		xlsimport.Cell{Column: 5, Kind: xlsimport.Number, Number: 0.5, Format: 20},
		xlsimport.Cell{Column: 6, Kind: xlsimport.Number, Number: 1, Format: 2},
	)
	f, err := book.BuildXLSX(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for axis, want := range map[string]string{"A1": "中文", "B1": "TRUE", "C1": "#DIV/0!", "D1": "01-02-04", "E1": "1904-02-29 12:00", "F1": "12:00", "G1": "1.00"} {
		got, err := f.GetCellValue("S", axis)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; 期望 %q", axis, got, err, want)
		}
	}
}

func TestLibreOfficeTolerantCellValues(t *testing.T) {
	nonZeroBool := []byte{0, 0, 0, 0, 0, 0, 2, 0}
	unknownError := []byte{0, 0, 1, 0, 0, 0, 255, 1}
	mul := make([]byte, 12)
	binary.LittleEndian.PutUint16(mul[2:], 2)
	binary.LittleEndian.PutUint32(mul[6:], 0x7ff00000)
	binary.LittleEndian.PutUint16(mul[10:], 2)
	cells := append(rec(0x0205, nonZeroBool), rec(0x0205, unknownError)...)
	cells = append(cells, rec(0x00bd, mul)...)
	book, err := xlsimport.ReadBIFF(context.Background(), globals(cells))
	if err != nil {
		t.Fatal(err)
	}
	f, err := book.BuildXLSX(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if v, _ := f.GetCellValue("S", "A1"); v != "TRUE" {
		t.Fatalf("布尔容错错误：%q", v)
	}
	if v, _ := f.GetCellValue("S", "B1"); v != "#VALUE!" {
		t.Fatalf("未知错误码回退错误：%q", v)
	}
	if v, _ := f.GetCellValue("S", "C1"); v != "" {
		t.Fatalf("无穷值应跳过：%q", v)
	}
}

func TestInlineLabelRStringAndMetadataRecord(t *testing.T) {
	label := append(make([]byte, 6), 2, 0, 1, 0x2d, 0x4e)
	cells := append(rec(0x0204, label), rec(0x003c, []byte{1, 0x87, 0x65})...)
	rstr := append([]byte{0, 0, 1, 0, 0, 0}, 2, 0, 1, 0x2d, 0x4e)
	cells = append(cells, rec(0x00d6, rstr)...)
	cells = append(cells, rec(0x003c, []byte{1, 0x87, 0x65, 1, 0, 0, 0, 0})...)
	biff2Int := []byte{0, 0, 2, 0, 0, 0, 0, 42, 0}
	cells = append(cells, rec(0x0002, biff2Int)...)
	cells = append(cells, rec(0xfefe, []byte{1})...)

	book, err := xlsimport.ReadBIFF(context.Background(), globals(cells))
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Sheets[0].Cells) != 3 {
		t.Fatalf("单元格数量不符：%d", len(book.Sheets[0].Cells))
	}
	if got := book.Sheets[0].Cells[0].Text; got != "中文" {
		t.Fatalf("内嵌 LABEL 错位：%q", got)
	}
	if got := book.Sheets[0].Cells[1].Text; got != "中文" {
		t.Fatalf("RSTRING 富文本错位：%q", got)
	}
	if got := book.Sheets[0].Cells[2].Number; got != 42 {
		t.Fatalf("BIFF2 INTEGER 解析错误：%v", got)
	}
}

func TestPrinterSettingsAndContinuationPreserveCells(t *testing.T) {
	printer := rec(0x004d, []byte{0, 0, 3, 2, 14, 0, 255, 255})
	printer = append(printer, rec(0x003c, []byte{0xfd, 0, 10, 0, 7, 8, 9})...)
	number := make([]byte, 14)
	binary.LittleEndian.PutUint64(number[6:], math.Float64bits(12345))
	cells := append(printer, rec(0x0203, number)...)
	book, err := xlsimport.ReadBIFF(context.Background(), globals(cells))
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Sheets[0].Cells) != 1 || book.Sheets[0].Cells[0].Number != 12345 {
		t.Fatal("打印设置影响了单元格内容")
	}
}

func TestMetadataDoesNotInterruptValueRecords(t *testing.T) {
	for _, id := range []uint16{0x004d, 0x0090, 0x0099, 0x01b2, 0x01ba, 0x01be, 0x01c2, 0x0862, 0x0874, 0x088b, 0x089c, 0x0018, 0x0050, 0x0051, 0xfefe} {
		t.Run(fmt.Sprintf("0x%04X", id), func(t *testing.T) {
			left, right := make([]byte, 14), make([]byte, 14)
			binary.LittleEndian.PutUint64(left[6:], math.Float64bits(123))
			binary.LittleEndian.PutUint16(right[2:], 1)
			binary.LittleEndian.PutUint64(right[6:], math.Float64bits(456))
			cells := append(rec(0x0203, left), rec(id, []byte{0, 0, 0xfd, 0, 10, 0})...)
			cells = append(cells, rec(0x0203, right)...)
			book, err := xlsimport.ReadBIFF(context.Background(), globals(cells))
			if err != nil {
				t.Fatal(err)
			}
			if c := book.Sheets[0].Cells; len(c) != 2 || c[0].Number != 123 || c[1].Number != 456 {
				t.Fatal("非值记录前后的单元格丢失")
			}
		})
	}
}

func TestNestedSubstreamsDoNotEndWorksheet(t *testing.T) {
	chart := rec(0x0809, append(le16(0x0600), le16(0x20)...))
	chart = append(chart, rec(0x0209, []byte{0, 0, 0, 0})...)
	chart = append(chart, rec(0x000a, nil)...)
	chart = append(chart, rec(0x000a, nil)...)
	number := make([]byte, 14)
	binary.LittleEndian.PutUint64(number[6:], math.Float64bits(789))
	cells := append(chart, rec(0x0203, number)...)
	book, err := xlsimport.ReadBIFF(context.Background(), globals(cells))
	if err != nil {
		t.Fatal(err)
	}
	if c := book.Sheets[0].Cells; len(c) != 1 || c[0].Number != 789 {
		t.Fatal("子流 EOF 提前终止了工作表")
	}
	if _, err = xlsimport.ReadBIFF(context.Background(), globals(chart[:len(chart)-4])); !errors.Is(err, xlsimport.ErrMalformed) {
		t.Fatalf("未闭合子流应报错：%v", err)
	}
}

func TestLocalizedFormatsAndFallback(t *testing.T) {
	book := &xlsimport.Workbook{
		Country: 86,
		Formats: map[uint16]string{
			164: `#,##0.00;[红色]-#,##0.00`,
		},
		Sheets: []xlsimport.Sheet{{
			Name: "S",
			Cells: []xlsimport.Cell{
				{Row: 0, Column: 0, Kind: xlsimport.Number, Number: 45659, Format: 31},
				{Row: 0, Column: 1, Kind: xlsimport.Number, Number: 1234.5, Format: 7},
				{Row: 0, Column: 2, Kind: xlsimport.Number, Number: -12.5, Format: 164},
				{Row: 0, Column: 3, Kind: xlsimport.Number, Number: 99, Format: 100},
				{Row: 0, Column: 4, Kind: xlsimport.Text, Text: "00012", Format: 100},
			},
		}},
	}
	f, err := book.BuildXLSX(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for axis, want := range map[string]string{
		"A1": "2025年1月2日",
		"B1": "¥1,234.50",
		"C1": "-12.50",
		"D1": "99",
		"E1": "00012",
	} {
		if got, err := f.GetCellValue("S", axis); err != nil || got != want {
			t.Errorf("%s: got %q (%v), want %q", axis, got, err, want)
		}
	}
}

func TestBIFF5CodePageAndLibreOfficeEdgeCases(t *testing.T) {
	gbkSheet := []byte{0xb1, 0xed, 0xb8, 0xf1}
	gbkText := []byte{0xd5, 0xc5, 0xc8, 0xfd}
	bof := rec(0x0809, append(le16(0x0500), le16(5)...))
	cp := rec(0x0042, le16(936))
	xf := rec(0x00e0, make([]byte, 16))
	chartBound := append([]byte{0, 0, 0, 0, 0, 2, 1}, 'C')
	sheetBound := append([]byte{0, 0, 0, 0, 0, 0, byte(len(gbkSheet))}, gbkSheet...)
	eof := rec(0x000a, nil)
	headerLen := len(bof) + len(cp) + len(xf) + 4 + len(chartBound) + 4 + len(sheetBound) + len(eof)
	binary.LittleEndian.PutUint32(sheetBound, uint32(headerLen))

	label := append(append(make([]byte, 6), le16(uint16(len(gbkText)))...), gbkText...)
	rstr := append(append([]byte{0, 0, 1, 0, 0, 0}, le16(uint16(len(gbkText)))...), gbkText...)
	sheetBOF := rec(0x0809, append(le16(0x0500), le16(0x10)...))
	stream := bytes.Join([][]byte{
		bof, cp, xf, rec(0x0085, chartBound), rec(0x0085, sheetBound), eof,
		sheetBOF, rec(0x0204, label), rec(0x00d6, rstr), eof,
		{0xde, 0xad, 0xbe, 0xef, 0x11},
	}, nil)

	book, err := xlsimport.ReadBIFF(context.Background(), stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Sheets) != 1 || book.Sheets[0].Name != "表格" {
		t.Fatalf("BIFF5 工作表解析错误：%+v", book.Sheets)
	}
	if len(book.Sheets[0].Cells) != 2 || book.Sheets[0].Cells[0].Text != "张三" || book.Sheets[0].Cells[1].Text != "张三" {
		t.Fatalf("BIFF5 GBK 单元格解析错误：%+v", book.Sheets[0].Cells)
	}

	strFormula := make([]byte, 22)
	strFormula[6], strFormula[12], strFormula[13] = 0, 255, 255
	blank := []byte{0, 0, 1, 0, 0, 0}
	orphanStr := rec(0x0207, []byte{1, 0, 0, 'X'})
	dup1 := make([]byte, 14)
	binary.LittleEndian.PutUint16(dup1[2:], 2)
	binary.LittleEndian.PutUint64(dup1[6:], math.Float64bits(111))
	dup2 := make([]byte, 14)
	binary.LittleEndian.PutUint16(dup2[2:], 2)
	binary.LittleEndian.PutUint64(dup2[6:], math.Float64bits(222))
	cells := bytes.Join([][]byte{rec(0x0006, strFormula), rec(0x0201, blank), orphanStr, rec(0x0203, dup1), rec(0x0203, dup2)}, nil)
	book2, err := xlsimport.ReadBIFF(context.Background(), globals(cells))
	if err != nil {
		t.Fatal(err)
	}
	f, err := book2.BuildXLSX(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if v, _ := f.GetCellValue("S", "A1"); v != "" {
		t.Fatalf("省略 STRING 的公式发生串位：%q", v)
	}
	if v, _ := f.GetCellValue("S", "C1"); v != "222" {
		t.Fatalf("重复单元格未以后写覆盖：%q", v)
	}

	used := map[string]bool{}
	n1 := xlsimport.UniqueSheetName("报表:2025/01?[测试]*\\", used)
	n2 := xlsimport.UniqueSheetName("报表:2025/01?[测试]*\\", used)
	n3 := xlsimport.UniqueSheetName(strings.Repeat("甲", 30)+"'乙", used)
	if strings.ContainsAny(n1, `\/?*[]:`) || n1 == n2 || len([]rune(n2)) > 31 || strings.HasSuffix(n3, "'") {
		t.Fatalf("工作表名清洗异常：%q / %q / %q", n1, n2, n3)
	}
}

func TestLongFilePathControlCharsAndChineseGeneral(t *testing.T) {
	ctx := context.Background()
	book := &xlsimport.Workbook{
		Formats: map[uint16]string{
			165: `G/通用格式`,
			166: `0"户"`,
		},
		Sheets: []xlsimport.Sheet{{
			Name: "台账",
			Cells: []xlsimport.Cell{
				{Row: 0, Column: 0, Kind: xlsimport.Text, Text: "姓名\x00\x0b\x1f"},
				{Row: 0, Column: 1, Kind: xlsimport.Text, Text: "户数"},
				{Row: 1, Column: 0, Kind: xlsimport.Text, Text: "李四\r\n备注"},
				{Row: 1, Column: 1, Kind: xlsimport.Number, Number: 248, Format: 165},
				{Row: 1, Column: 2, Kind: xlsimport.Number, Number: 248, Format: 166},
			},
		}},
	}
	deepDir := filepath.Join(
		t.TempDir(),
		"导入-历史归档台账第一批压缩包-1234567890",
		"第一级中文子目录名称较长用于测试路径上限",
		"第二级内嵌压缩包目录名称.zip.解压",
		"第三级街道社区网格台账汇总明细目录",
	)
	if err := os.MkdirAll(deepDir, 0755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(deepDir, "东街市属248.xlsx")
	if len(dest) <= 207 {
		t.Fatalf("测试路径未超过 207 字节：%d", len(dest))
	}
	if err := book.WriteXLSX(ctx, dest); err != nil {
		t.Fatalf("长路径 WriteXLSX 失败：%v", err)
	}
	f, err := excelize.OpenFile(dest)
	if err != nil {
		t.Fatalf("长路径 OpenFile 失败：%v", err)
	}
	defer f.Close()
	if v, err := f.GetCellValue("台账", "A1"); err != nil || v != "姓名" {
		t.Fatalf("控制字符清洗后读取异常：%q %v", v, err)
	}
	if v, err := f.GetCellValue("台账", "B2"); err != nil || v != "248" {
		t.Fatalf("G/通用格式 转换异常：%q %v", v, err)
	}
	if v, err := f.GetCellValue("台账", "C2"); err != nil || v != "248户" {
		t.Fatalf("自定义字面量格式转换异常：%q %v", v, err)
	}
}

func TestAlternateXLSFormats(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	htmlUTF8 := `<html><head><meta charset="gb2312"></head><body>
	<table>
		<tr><th rowspan="2">编号</th><th colspan="2">信息</th></tr>
		<tr><th>姓名</th><th>街道</th></tr>
		<tr><td>001</td><td>王五</td><td>东街165</td></tr>
	</table></body></html>`
	htmlGBK, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(htmlUTF8))
	if err != nil {
		t.Fatal(err)
	}
	htmlPath := filepath.Join(dir, "html_table.xls")
	_ = os.WriteFile(htmlPath, htmlGBK, 0644)
	htmlBook, err := xlsimport.ReadFile(ctx, htmlPath)
	if err != nil {
		t.Fatalf("HTML .xls 解析失败：%v", err)
	}
	f1, err := htmlBook.BuildXLSX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer f1.Close()
	if v, _ := f1.GetCellValue("Sheet1", "B2"); v != "姓名" {
		t.Fatalf("HTML rowspan 列对齐错误：B2=%q", v)
	}
	if v, _ := f1.GetCellValue("Sheet1", "C3"); v != "东街165" {
		t.Fatalf("HTML GBK 内容错误：C3=%q", v)
	}

	xmlContent := `<?xml version="1.0" encoding="UTF-8"?>
	<?mso-application progid="Excel.Sheet"?>
	<Workbook xmlns="urn:schemas-microsoft-com:office:spreadsheet"
	 xmlns:ss="urn:schemas-microsoft-com:office:spreadsheet">
	 <Worksheet ss:Name="名册">
	  <Table>
	   <Row><Cell><Data ss:Type="String">单号</Data></Cell><Cell><Data ss:Type="String">日期</Data></Cell></Row>
	   <Row><Cell ss:Index="1"><Data ss:Type="String">0099</Data></Cell><Cell><Data ss:Type="DateTime">2025-03-15T00:00:00.000</Data></Cell></Row>
	  </Table>
	 </Worksheet>
	</Workbook>`
	xmlPath := filepath.Join(dir, "xml2003.xls")
	_ = os.WriteFile(xmlPath, []byte(xmlContent), 0644)
	xmlBook, err := xlsimport.ReadFile(ctx, xmlPath)
	if err != nil {
		t.Fatalf("SpreadsheetML .xls 解析失败：%v", err)
	}
	f2, err := xmlBook.BuildXLSX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	if v, _ := f2.GetCellValue("名册", "A2"); v != "0099" {
		t.Fatalf("SpreadsheetML 文本错误：%q", v)
	}
	if v, _ := f2.GetCellValue("名册", "B2"); v != "2025-03-15" {
		t.Fatalf("SpreadsheetML 日期错误：%q", v)
	}

	disguisedPath := filepath.Join(dir, "disguised.xls")
	var buf bytes.Buffer
	if err := f2.Write(&buf); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(disguisedPath, buf.Bytes(), 0644)
	xlsxBook, err := xlsimport.ReadFile(ctx, disguisedPath)
	if err != nil {
		t.Fatalf("OOXML 伪装 .xls 解析失败：%v", err)
	}
	if len(xlsxBook.Sheets) != 1 || xlsxBook.Sheets[0].Name != "名册" {
		t.Fatalf("OOXML 伪装 .xls 工作表错误：%+v", xlsxBook.Sheets)
	}
}

func TestVelvetSweatshopDefaultDecryption(t *testing.T) {
	book, err := xlsimport.ReadFile(context.Background(), namedFixture(t, "default-password.b64"))
	if err != nil {
		t.Fatalf("默认保护密码 VelvetSweatshop 解密失败：%v", err)
	}
	if len(book.Sheets) != 1 || book.Sheets[0].Name != "S" || len(book.Sheets[0].Cells) != 1 || book.Sheets[0].Cells[0].Text != "中文" {
		t.Fatalf("解密后内容不匹配：%+v", book.Sheets)
	}
}

func TestWalkRowsNormalizesNegativeZero(t *testing.T) {
	book := &xlsimport.Workbook{
		Formats: map[uint16]string{},
		Sheets: []xlsimport.Sheet{{
			Name: "Sheet1",
			Cells: []xlsimport.Cell{
				{Row: 0, Column: 0, Kind: xlsimport.Text, Text: "数值"},
				{Row: 1, Column: 0, Kind: xlsimport.Number, Number: math.Copysign(0, -1)},
			},
		}},
	}
	var got []string
	err := book.WalkRows(context.Background(), func(_ string, rowNo int, row []string) error {
		if rowNo == 2 {
			got = append([]string(nil), row...)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "0" {
		t.Fatalf("负零格式化异常：%q", got)
	}
}
