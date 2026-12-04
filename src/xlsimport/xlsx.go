// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// 内置数值格式表参考 LibreOffice xlstyle.cxx (spBuiltInNumFmts) 与 Excelize langNumFmt。
package xlsimport

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"github.com/xuri/nfp"
)

// BuildXLSX 构建用于数据检索的值工作簿；对齐 LibreOffice 对单元格值、工作表名与内置/自定义数值格式的宽容处理。
func (b *Workbook) BuildXLSX(ctx context.Context) (f *excelize.File, err error) {
	if len(b.Sheets) == 0 {
		return nil, ErrMalformed
	}
	f = excelize.NewFile()
	resource := f
	defer func() {
		if recover() != nil {
			err = ErrMalformed
		}
		if err != nil {
			resource.Close()
			f = nil
		}
	}()
	if err = f.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &b.Date1904}); err != nil {
		return nil, err
	}
	styles := map[uint16]int{}
	var earlyDates *excelize.File
	defer func() {
		if earlyDates != nil {
			earlyDates.Close()
		}
	}()
	earlyDateStyles := map[uint16]int{}
	usedNames := map[string]bool{}
	for i, sheet := range b.Sheets {
		name := UniqueSheetName(sheet.Name, usedNames)
		if i == 0 {
			err = f.SetSheetName("Sheet1", name)
		} else {
			_, err = f.NewSheet(name)
		}
		if err != nil {
			return nil, err
		}
		for _, cell := range sheet.Cells {
			if err = ctx.Err(); err != nil {
				return nil, err
			}
			if cell.Kind == Empty {
				continue
			}
			axis, e := excelize.CoordinatesToCellName(cell.Column+1, cell.Row+1)
			if e != nil {
				continue
			}
			switch cell.Kind {
			case Text, Error:
				text := sanitizeXMLText(cell.Text)
				if text == "" && cell.Kind == Text {
					continue
				}
				err = f.SetCellStr(name, axis, text)
			case Number:
				if b.Date1904 && cell.Number >= 0 && cell.Number < 62 {
					style, checked := earlyDateStyles[cell.Format]
					if !checked {
						if b.calendarFormat(cell.Format) {
							if earlyDates == nil {
								earlyDates = excelize.NewFile()
							}
							style = b.createStyle(earlyDates, cell.Format)
						}
						earlyDateStyles[cell.Format] = style
					}
					if style != 0 {
						value, err := formatEarly1904Date(earlyDates, cell.Number, style)
						if err != nil {
							return nil, err
						}
						if err := f.SetCellStr(name, axis, value); err != nil {
							return nil, err
						}
						continue
					}
				}
				err = f.SetCellFloat(name, axis, cell.Number, -1, 64)
			case Boolean:
				err = f.SetCellBool(name, axis, cell.Bool)
			default:
				continue
			}
			if err != nil {
				return nil, err
			}
			// 文本、布尔和错误显示值通常不依赖数值格式；避免误套日期格式。
			if cell.Kind != Number || cell.Format == 0 {
				continue
			}
			style, ok := styles[cell.Format]
			if !ok {
				style = b.createStyle(f, cell.Format)
				styles[cell.Format] = style
			}
			if style != 0 {
				if err = f.SetCellStyle(name, axis, axis, style); err != nil {
					return nil, err
				}
			}
		}
	}
	return f, nil
}

func (b *Workbook) calendarFormat(id uint16) bool {
	code, custom := b.Formats[id]
	if !custom {
		if (id >= 14 && id <= 17) || id == 22 {
			return true
		}
		code, custom = localizedBuiltinFormat(id, b.Country)
	}
	if !custom {
		return false
	}
	parser := nfp.NumberFormatParser()
	sections := parser.Parse(normalizeFormatCode(code))
	if len(sections) == 0 {
		return false
	}
	var month, clock bool
	for _, token := range sections[0].Items {
		if token.TType == nfp.TokenTypeDateTimes {
			value := strings.ToLower(token.TValue)
			if value == "am/pm" || value == "a/p" {
				clock = true
				continue
			}
			if strings.ContainsAny(value, "ydaeg") {
				return true
			}
			month = month || strings.Contains(value, "m")
			clock = clock || strings.ContainsAny(value, "hs")
		}
		clock = clock || token.TType == nfp.TokenTypeElapsedDateTimes
	}
	return month && !clock
}

// Excelize 2.11 applies the 1900 leap-year adjustment to early 1904 calendar dates.
// Format an equivalent 1900 serial and cache the display text in the searchable copy.
func formatEarly1904Date(file *excelize.File, serial float64, style int) (string, error) {
	const daysBetweenEpochs = 1462
	if err := file.SetCellFloat("Sheet1", "A1", serial+daysBetweenEpochs, -1, 64); err != nil {
		return "", err
	}
	if err := file.SetCellStyle("Sheet1", "A1", "A1", style); err != nil {
		return "", err
	}
	return file.GetCellValue("Sheet1", "A1")
}

func (b *Workbook) createStyle(f *excelize.File, formatID uint16) int {
	var def excelize.Style
	if custom, exists := b.Formats[formatID]; exists {
		normalized := normalizeFormatCode(sanitizeXMLText(custom))
		if n := len(utf16.Encode([]rune(normalized))); n > 0 && n <= 255 {
			def.CustomNumFmt = &normalized
		} else {
			return 0
		}
	} else if supportedBuiltinFormat(formatID) {
		def.NumFmt = int(formatID)
	} else if localized, ok := localizedBuiltinFormat(formatID, b.Country); ok {
		def.CustomNumFmt = &localized
	} else {
		// 对齐 LibreOffice：未知或缺失的内置格式回退为 General，不阻断整份工作簿导入。
		return 0
	}
	style, err := f.NewStyle(&def)
	if err != nil {
		return 0
	}
	return style
}

// WriteXLSX 只创建新文件，验证完成前不向目标路径写入任何内容。
// 直接使用 File.Write(io.Writer) 写入文件句柄，绕过 excelize.SaveAs 对路径 207 字节的人为限制。
func (b *Workbook) WriteXLSX(ctx context.Context, dest string) error {
	f, err := b.BuildXLSX(ctx)
	if err != nil {
		return err
	}
	defer f.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".xls-import-*.xlsx")
	if err != nil {
		return err
	}
	path := tmp.Name()
	defer os.Remove(path)
	writeErr := f.Write(tmp)
	closeTmpErr := tmp.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeTmpErr != nil {
		return closeTmpErr
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// 优先同目录原子硬链接，既保证不覆盖已有文件（返回 os.ErrExist），又免去二次磁盘拷贝。
	if linkErr := os.Link(path, dest); linkErr == nil {
		if err = ctx.Err(); err != nil {
			os.Remove(dest)
			return err
		}
		return nil
	} else if os.IsExist(linkErr) {
		return linkErr
	}
	// 某些文件系统不支持硬链接，回退为 O_EXCL 安全拷贝。
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		os.Remove(dest)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(dest)
		return closeErr
	}
	if err = ctx.Err(); err != nil {
		os.Remove(dest)
		return err
	}
	return nil
}

// sanitizeXMLText 剥离旧版 XLS 中偶发的 XML 1.0 非法控制字符，保留 \t、\n，并将 \r\n / \r 归一为 \n，
// 防止生成的 XLSX 在读取阶段触发 XML 解析错误。
func sanitizeXMLText(s string) string {
	if s == "" {
		return ""
	}
	if strings.ContainsRune(s, '\r') {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\r", "\n")
	}
	clean := true
	for _, r := range s {
		if !validXMLRune(r) {
			clean = false
			break
		}
	}
	if clean && utf8.ValidString(s) {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if r == utf8.RuneError {
			continue
		}
		if validXMLRune(r) {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func validXMLRune(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D ||
		(r >= 0x20 && r <= 0xD7FF) ||
		(r >= 0xE000 && r <= 0xFFFD) ||
		(r >= 0x10000 && r <= 0x10FFFF)
}

// supportedBuiltinFormat 返回 Excelize 原生内置渲染的通用格式 ID。
func supportedBuiltinFormat(id uint16) bool {
	return id <= 4 || (id >= 9 && id <= 22) || (id >= 37 && id <= 49)
}

// localizedBuiltinFormat 对齐 LibreOffice xlstyle.cxx (spBuiltInNumFmts) 映射货币 (5~8)
// 及东亚地区内置日期时间格式 (27~36, 50~58)。
func localizedBuiltinFormat(id uint16, country uint16) (string, bool) {
	switch id {
	case 5, 6, 7, 8:
		sym := "$"
		if country == 86 || country == 81 {
			sym = "¥"
		}
		switch id {
		case 5:
			return fmt.Sprintf(`"%s"#,##0;-"%s"#,##0`, sym, sym), true
		case 6:
			return fmt.Sprintf(`"%s"#,##0;[Red]-"%s"#,##0`, sym, sym), true
		case 7:
			return fmt.Sprintf(`"%s"#,##0.00;-"%s"#,##0.00`, sym, sym), true
		case 8:
			return fmt.Sprintf(`"%s"#,##0.00;[Red]-"%s"#,##0.00`, sym, sym), true
		}
	}
	var table map[uint16]string
	switch country {
	case 886:
		table = builtinZhTW
	case 81:
		table = builtinJaJP
	case 82:
		table = builtinKoKR
	default:
		table = builtinZhCN
	}
	code, ok := table[id]
	return code, ok
}

var builtinZhCN = map[uint16]string{
	27: `yyyy"年"m"月"`,
	28: `m"月"d"日"`,
	29: `m"月"d"日"`,
	30: `m/d/yy`,
	31: `yyyy"年"m"月"d"日"`,
	32: `h"时"mm"分"`,
	33: `h"时"mm"分"ss"秒"`,
	34: `上午/下午h"时"mm"分"`,
	35: `上午/下午h"时"mm"分"ss"秒"`,
	36: `yyyy"年"m"月"`,
	50: `yyyy"年"m"月"`,
	51: `m"月"d"日"`,
	52: `yyyy"年"m"月"`,
	53: `m"月"d"日"`,
	54: `m"月"d"日"`,
	55: `上午/下午h"时"mm"分"`,
	56: `上午/下午h"时"mm"分"ss"秒"`,
	57: `yyyy"年"m"月"`,
	58: `m"月"d"日"`,
}

var builtinZhTW = map[uint16]string{
	27: `[$-404]e/m/d`,
	28: `[$-404]e"年"m"月"d"日"`,
	29: `[$-404]e"年"m"月"d"日"`,
	30: `m/d/yy`,
	31: `yyyy"年"m"月"d"日"`,
	32: `hh"時"mm"分"`,
	33: `hh"時"mm"分"ss"秒"`,
	34: `上午/下午hh"時"mm"分"`,
	35: `上午/下午hh"時"mm"分"ss"秒"`,
	36: `[$-404]e/m/d`,
	50: `[$-404]e/m/d`,
	51: `[$-404]e"年"m"月"d"日"`,
	52: `上午/下午hh"時"mm"分"`,
	53: `上午/下午hh"時"mm"分"ss"秒"`,
	54: `[$-404]e"年"m"月"d"日"`,
	55: `上午/下午hh"時"mm"分"`,
	56: `上午/下午hh"時"mm"分"ss"秒"`,
	57: `[$-404]e/m/d`,
	58: `[$-404]e"年"m"月"d"日"`,
}

var builtinJaJP = map[uint16]string{
	27: `[$-411]ge.m.d`,
	28: `[$-411]ggge"年"m"月"d"日"`,
	29: `[$-411]ggge"年"m"月"d"日"`,
	30: `m/d/yy`,
	31: `yyyy"年"m"月"d"日"`,
	32: `h"時"mm"分"`,
	33: `h"時"mm"分"ss"秒"`,
	34: `yyyy"年"m"月"`,
	35: `m"月"d"日"`,
	36: `[$-411]ge.m.d`,
	50: `[$-411]ge.m.d`,
	51: `[$-411]ggge"年"m"月"d"日"`,
	52: `yyyy"年"m"月"`,
	53: `m"月"d"日"`,
	54: `[$-411]ggge"年"m"月"d"日"`,
	55: `yyyy"年"m"月"`,
	56: `m"月"d"日"`,
	57: `[$-411]ge.m.d`,
	58: `[$-411]ggge"年"m"月"d"日"`,
}

var builtinKoKR = map[uint16]string{
	27: `yyyy"年" mm"月" dd"日"`,
	28: `mm-dd`,
	29: `mm-dd`,
	30: `mm-dd-yy`,
	31: `yyyy"년" mm"월" dd"일"`,
	32: `h"시" mm"분"`,
	33: `h"시" mm"분" ss"초"`,
	34: `yyyy-mm-dd`,
	35: `yyyy-mm-dd`,
	36: `yyyy"年" mm"月" dd"日"`,
	50: `yyyy"年" mm"月" dd"日"`,
	51: `mm-dd`,
	52: `yyyy-mm-dd`,
	53: `yyyy-mm-dd`,
	54: `mm-dd`,
	55: `yyyy-mm-dd`,
	56: `yyyy-mm-dd`,
	57: `yyyy"年" mm"月" dd"日"`,
	58: `mm-dd`,
}

var localizedColorReplacer = strings.NewReplacer(
	"G/通用格式", "General",
	"[红色]", "[Red]",
	"[紅色]", "[Red]",
	"[蓝色]", "[Blue]",
	"[藍色]", "[Blue]",
	"[绿色]", "[Green]",
	"[綠色]", "[Green]",
	"[黄色]", "[Yellow]",
	"[黃色]", "[Yellow]",
	"[黑色]", "[Black]",
	"[白色]", "[White]",
	"[青色]", "[Cyan]",
	"[洋红]", "[Magenta]",
	"[洋紅]", "[Magenta]",
)

func normalizeFormatCode(format string) string {
	return localizedColorReplacer.Replace(format)
}

func UniqueSheetName(raw string, used map[string]bool) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r == '\\' || r == '/' || r == '?' || r == '*' || r == '[' || r == ']' || r == ':':
			return '_'
		case r < 0x20 || !validXMLRune(r):
			return -1
		}
		return r
	}, raw)
	cleaned = strings.Trim(cleaned, "'")
	runes := []rune(cleaned)
	if len(runes) > 31 {
		runes = runes[:31]
	}
	cleaned = strings.Trim(string(runes), "'")
	if cleaned == "" {
		cleaned = "Sheet"
	}
	runes = []rune(cleaned)
	if !used[strings.ToLower(cleaned)] {
		used[strings.ToLower(cleaned)] = true
		return cleaned
	}
	for suffix := 2; ; suffix++ {
		tail := "_" + strconv.Itoa(suffix)
		base := runes
		if maxBase := 31 - len([]rune(tail)); len(base) > maxBase {
			base = base[:maxBase]
		}
		baseStr := strings.TrimRight(string(base), "'")
		if baseStr == "" {
			baseStr = "Sheet"
		}
		candidate := baseStr + tail
		if !used[strings.ToLower(candidate)] {
			used[strings.ToLower(candidate)] = true
			return candidate
		}
	}
}
