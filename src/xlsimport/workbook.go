// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
// SPDX-License-Identifier: MPL-2.0
// 许可范围与来源参见 third_party/xlsimport/NOTICE。
//
// BIFF5/BIFF8 导入处理移植参考：LibreOffice read.cxx、impop.cxx、xicontent.cxx、xistyle.cxx。
// 固定来源及 Apache 历史声明见本目录 NOTICE。
package xlsimport

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"unicode/utf16"

	"github.com/richardlehane/mscfb"
)

type Kind uint8

// MaxFileBytes 限制输入工作簿的文件大小。
const MaxFileBytes = maxStreamBytes

const (
	Text Kind = iota
	Number
	Boolean
	Error
	Empty
)

type Cell struct {
	Row, Column int
	Kind        Kind
	Text        string
	Number      float64
	Bool        bool
	Format      uint16
	Formula     bool
}

type Sheet struct {
	Name  string
	Cells []Cell
}

type Workbook struct {
	Sheets   []Sheet
	Formats  map[uint16]string
	Date1904 bool
	Country  uint16
}

type boundsheet struct {
	name   string
	offset uint32
}

type rawXF struct {
	formatID uint16
	parent   int
	isCell   bool
	fmtUsed  bool
}

// ReadFile 读取旧版 OLE/BIFF 工作簿，也识别受支持的同后缀替代格式。文件上限为 64 MiB。
func ReadFile(ctx context.Context, path string) (book *Workbook, err error) {
	defer func() {
		if recover() != nil {
			book = nil
			err = ErrMalformed
		}
	}()
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	stat, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if stat.Size() < 8 {
		return nil, ErrMalformed
	}
	if stat.Size() > MaxFileBytes {
		return nil, ErrLimit
	}
	var probe [512]byte
	nRead, e := f.ReadAt(probe[:], 0)
	if e != nil && e != io.EOF {
		return nil, e
	}
	// 非 OLE 容器：检查是否为裸 BIFF 流，或 LibreOffice 原生支持的 OOXML/SpreadsheetML/HTML 伪装 .xls。
	if nRead < 512 || binary.LittleEndian.Uint64(probe[:8]) != 0xe11ab1a1e011cfd0 {
		if nRead >= 8 && isBOF(binary.LittleEndian.Uint16(probe[:2])) {
			stream, readErr := io.ReadAll(io.LimitReader(f, maxStreamBytes+1))
			if readErr != nil {
				return nil, readErr
			}
			return ReadBIFF(ctx, stream)
		}
		return readAlternateXLS(ctx, f)
	}
	shift := binary.LittleEndian.Uint16(probe[30:])
	if shift != 9 && shift != 12 {
		return nil, ErrMalformed
	}
	const maxSafeSectors = (maxStreamBytes >> 9) + 1024
	for _, off := range []int{44, 64, 72} {
		if uint64(binary.LittleEndian.Uint32(probe[off:])) > maxSafeSectors {
			return nil, ErrMalformed
		}
	}
	compound, e := mscfb.New(f)
	if e != nil {
		return nil, fmt.Errorf("%w：%v", ErrMalformed, e)
	}
	// 对齐 LibreOffice SotStorage：优先查找根目录下的 Workbook / Book 流（大小写不敏感），
	// 避免误读内嵌 OLE 对象子目录中的同名流。
	var fallback []byte
	for entry, e := compound.Next(); e == nil; entry, e = compound.Next() {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		if !strings.EqualFold(entry.Name, "Workbook") && !strings.EqualFold(entry.Name, "Book") {
			continue
		}
		stream, readErr := io.ReadAll(io.LimitReader(entry, maxStreamBytes+1))
		if readErr != nil {
			return nil, readErr
		}
		if len(entry.Path) == 0 {
			return ReadBIFF(ctx, stream)
		}
		if fallback == nil {
			fallback = stream
		}
	}
	if fallback != nil {
		return ReadBIFF(ctx, fallback)
	}
	return nil, fmt.Errorf("%w：缺少 Workbook 数据流", ErrMalformed)
}

func ReadBIFF(ctx context.Context, data []byte) (*Workbook, error) {
	rs, e := SplitRecords(data)
	if e != nil {
		return nil, e
	}
	if len(rs) == 0 || !isBOF(rs[0].id) || len(rs[0].data) < 4 {
		return nil, ErrMalformed
	}
	bofVer := binary.LittleEndian.Uint16(rs[0].data)
	bofType := binary.LittleEndian.Uint16(rs[0].data[2:])

	biff := 8
	switch rs[0].id {
	case 0x0009:
		biff = 2
	case 0x0209:
		biff = 3
	case 0x0409:
		biff = 4
	case 0x0809:
		if bofVer == 0x0600 {
			biff = 8
		} else if bofVer == 0x0500 {
			biff = 5
		} else {
			return nil, fmt.Errorf("%w：未知 BIFF 版本 0x%04X", ErrUnsupported, bofVer)
		}
	}

	// 单工作表流（BIFF2/3/4 或直接以 Worksheet BOF 开头的流）。
	if bofType == 0x0010 {
		book := &Workbook{Formats: map[uint16]string{}}
		count := 0
		sheet, err := readSheet(ctx, rs, 0, "Sheet1", biff, 1252, nil, nil, &count)
		if err != nil {
			return nil, err
		}
		book.Sheets = append(book.Sheets, sheet)
		return book, nil
	}
	if bofType != 0x0005 {
		return nil, fmt.Errorf("%w：不支持的工作簿类型 0x%04X", ErrUnsupported, bofType)
	}

	book := &Workbook{Formats: map[uint16]string{}}
	var sharedStrings []string
	var rawXFs []rawXF
	var sheets []boundsheet
	var macroSheets []boundsheet
	codePage := uint16(1252)
	globalEndIdx := len(rs) - 1
	decrypted := false

	for i := 1; i < len(rs); i++ {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		r := rs[i]
		if r.id == 0x000a {
			globalEndIdx = i
			break
		}
		switch r.id {
		case 0x002f:
			// 对齐 LibreOffice XclImpDecryptHelper：尝试内置默认工作簿保护密码 "VelvetSweatshop"。
			dec := tryDefaultDecrypter(r.data, biff)
			if dec == nil {
				return nil, fmt.Errorf("%w：加密工作簿", ErrUnsupported)
			}
			if !decrypted {
				decryptRecords(rs, i+1, dec)
				decrypted = true
			}
		case 0x0022:
			if len(r.data) >= 2 {
				book.Date1904 = binary.LittleEndian.Uint16(r.data) != 0
			}
		case 0x0042:
			if len(r.data) >= 2 {
				codePage = binary.LittleEndian.Uint16(r.data)
			}
		case 0x008c:
			if len(r.data) >= 4 {
				winCountry := binary.LittleEndian.Uint16(r.data[2:])
				defCountry := binary.LittleEndian.Uint16(r.data[0:])
				if winCountry != 0 {
					book.Country = winCountry
				} else {
					book.Country = defCountry
				}
			}
		case 0x0085:
			if len(r.data) < 7 {
				return nil, ErrMalformed
			}
			// 对齐 LibreOffice ImportExcel::Boundsheet：
			// 普通工作表 (0x00) 正常读取；跳过图表页 (0x02) 和 VBA 模块 (0x06)；
			// 宏表 (0x01) 仅当全书无普通工作表时回退读取。
			if r.data[5] != 0x00 && r.data[5] != 0x01 {
				continue
			}
			name, ok := decodeBoundsheetName(r.data, biff, codePage)
			if !ok {
				return nil, ErrMalformed
			}
			bs := boundsheet{
				name:   name,
				offset: binary.LittleEndian.Uint32(r.data),
			}
			if r.data[5] == 0x00 {
				sheets = append(sheets, bs)
				if len(sheets) > 256 {
					return nil, ErrLimit
				}
			} else if len(macroSheets) < 256 {
				macroSheets = append(macroSheets, bs)
			}
		case 0x00fc:
			segs, last := continued(rs, i)
			sharedStrings, e = ParseSST(segs)
			if e != nil {
				return nil, fmt.Errorf("SST：%w", e)
			}
			i = last
		case 0x00e0:
			if biff >= 8 && len(r.data) >= 20 {
				flags := binary.LittleEndian.Uint16(r.data[4:])
				rawXFs = append(rawXFs, rawXF{
					formatID: binary.LittleEndian.Uint16(r.data[2:]),
					parent:   int((flags >> 4) & 0x0fff),
					isCell:   flags&0x0004 == 0,
					fmtUsed:  r.data[9]&0x04 != 0,
				})
			} else if len(r.data) >= 16 {
				flags := binary.LittleEndian.Uint16(r.data[4:])
				rawXFs = append(rawXFs, rawXF{
					formatID: binary.LittleEndian.Uint16(r.data[2:]),
					parent:   int((flags >> 4) & 0x0fff),
					isCell:   flags&0x0004 == 0,
					fmtUsed:  r.data[7]&0x04 != 0,
				})
			}
		case 0x001e, 0x041e:
			if len(r.data) < 3 {
				continue
			}
			if r.id == 0x001e {
				n := int(r.data[0])
				if 1+n <= len(r.data) {
					book.Formats[uint16(len(book.Formats)+164)] = decodeCodePage(r.data[1:1+n], codePage)
				}
				continue
			}
			id := binary.LittleEndian.Uint16(r.data)
			if biff >= 8 {
				if len(r.data) < 5 {
					continue
				}
				segs, last := continued(rs, i)
				segs[0] = segs[0][2:]
				if text, err := segmentsReader(segs).unicodeString(); err == nil {
					book.Formats[id] = text
				}
				i = last
			} else {
				n := int(r.data[2])
				if 3+n <= len(r.data) {
					book.Formats[id] = decodeCodePage(r.data[3:3+n], codePage)
				}
			}
		}
	}
	if len(sheets) == 0 {
		sheets = macroSheets
	}
	if len(sheets) == 0 {
		return nil, ErrMalformed
	}

	// 解析 XF 最终数值格式索引（对齐 LibreOffice XclImpXF 对未显式指定格式时的父样式继承）。
	xfs := make([]uint16, len(rawXFs))
	for i, xf := range rawXFs {
		fmtID := xf.formatID
		if xf.isCell && !xf.fmtUsed && fmtID == 0 && xf.parent < len(rawXFs) && xf.parent != i {
			fmtID = rawXFs[xf.parent].formatID
		}
		xfs[i] = fmtID
	}

	offsets := make(map[int]int, len(rs))
	var fallbackSheetBOFs []int
	for i, r := range rs {
		offsets[r.offset] = i
		if i > globalEndIdx && isBOF(r.id) && len(r.data) >= 4 && binary.LittleEndian.Uint16(r.data[2:]) == 0x0010 {
			fallbackSheetBOFs = append(fallbackSheetBOFs, i)
		}
	}

	count := 0
	for idx, sheet := range sheets {
		start, ok := offsets[int(sheet.offset)]
		if !ok || !isBOF(rs[start].id) {
			// 某些第三方导出工具会写错 BOUNDSHEET 的流偏移，按顺序回退到对应的工作表 BOF。
			if idx < len(fallbackSheetBOFs) {
				start = fallbackSheetBOFs[idx]
			} else {
				return nil, ErrMalformed
			}
		}
		parsed, e := readSheet(ctx, rs, start, sheet.name, biff, codePage, sharedStrings, xfs, &count)
		if e != nil {
			return nil, e
		}
		book.Sheets = append(book.Sheets, parsed)
	}
	return book, nil
}

func decodeBoundsheetName(data []byte, biff int, codePage uint16) (string, bool) {
	if biff >= 8 {
		if len(data) < 8 {
			return "", false
		}
		n := int(data[6])
		wide := data[7] & 0x01
		width := int(wide) + 1
		if len(data) < 8+n*width {
			return "", false
		}
		units := make([]uint16, n)
		for j := range units {
			if wide == 1 {
				units[j] = binary.LittleEndian.Uint16(data[8+j*2:])
			} else {
				units[j] = uint16(data[8+j])
			}
		}
		return string(utf16.Decode(units)), true
	}
	n := int(data[6])
	if len(data) < 7+n {
		return "", false
	}
	return decodeCodePage(data[7:7+n], codePage), true
}

func segmentsReader(data [][]byte) *segments { return &segments{data: data} }

func xfFormat(xfs []uint16, idx int) uint16 {
	if idx >= 0 && idx < len(xfs) {
		return xfs[idx]
	}
	return 0
}

func readSheet(ctx context.Context, rs []record, start int, name string, biff int, codePage uint16, sharedStrings []string, xfs []uint16, count *int) (Sheet, error) {
	out := Sheet{Name: name}
	r := rs[start]
	if !isBOF(r.id) || len(r.data) < 4 {
		return out, ErrMalformed
	}
	pending := -1
	ended := false
	positions := make(map[int]int)

	// 遇到下一个单元格记录、子流或 EOF 时，若前一个公式仍在等待 STRING (0x0207)，
	// 对齐 LibreOffice 行为：将其视为空字符串结果并清除 pending，避免误报或串位。
	flushPending := func() {
		if pending >= 0 {
			out.Cells[pending].Kind = Empty
			out.Cells[pending].Text = ""
			pending = -1
		}
	}

	add := func(c Cell) error {
		if c.Column < 0 || c.Column > 255 || c.Row < 0 || c.Row > 65535 {
			return nil
		}
		if c.Kind == Number && (math.IsNaN(c.Number) || math.IsInf(c.Number, 0)) {
			return nil
		}
		key := c.Row*256 + c.Column
		if idx, exists := positions[key]; exists {
			// 对齐 LibreOffice：重复坐标单元格由后写入值覆盖先写入值。
			out.Cells[idx] = c
			return nil
		}
		*count = *count + 1
		if *count > maxCells {
			return ErrLimit
		}
		positions[key] = len(out.Cells)
		out.Cells = append(out.Cells, c)
		return nil
	}

	for i := start + 1; i < len(rs); i++ {
		if e := ctx.Err(); e != nil {
			return out, e
		}
		r := rs[i]
		if r.id == 0x000a {
			flushPending()
			ended = true
			break
		}
		if isBOF(r.id) {
			flushPending()
			// 对齐 LibreOffice EXC_STATE_SHEET：跳过内嵌图表等子流，
			// 子流的 EOF 不能被误认为当前工作表结束。
			last, err := skipSubstream(ctx, rs, i)
			if err != nil {
				return out, err
			}
			i = last
			continue
		}
		switch r.id {
		case 0x002f:
			return out, fmt.Errorf("%w：加密工作簿", ErrUnsupported)
		case 0x0001, 0x0201, 0x00be:
			// BLANK / MULBLANK：不存值，但属于单元格记录，必须终止前一个公式的 STRING 等待状态。
			flushPending()
		case 0x00fd, 0x0203, 0x007e, 0x027e, 0x0205, 0x0006, 0x0204, 0x00d6:
			flushPending()
			if len(r.data) < 6 {
				return out, ErrMalformed
			}
			row := int(binary.LittleEndian.Uint16(r.data))
			col := int(binary.LittleEndian.Uint16(r.data[2:]))
			xf := int(binary.LittleEndian.Uint16(r.data[4:]))
			cell := Cell{Row: row, Column: col, Format: xfFormat(xfs, xf)}
			isPendingStr := false

			switch r.id {
			case 0x00fd: // LABELSST
				if len(r.data) < 10 {
					return out, ErrMalformed
				}
				index := binary.LittleEndian.Uint32(r.data[6:])
				if uint64(index) >= uint64(len(sharedStrings)) {
					return out, ErrMalformed
				}
				cell.Kind = Text
				cell.Text = sharedStrings[index]
			case 0x0203: // NUMBER
				if len(r.data) < 14 {
					return out, ErrMalformed
				}
				cell.Kind = Number
				cell.Number = math.Float64frombits(binary.LittleEndian.Uint64(r.data[6:]))
			case 0x007e, 0x027e: // RK
				if len(r.data) < 10 {
					return out, ErrMalformed
				}
				cell.Kind = Number
				cell.Number = DecodeRK(binary.LittleEndian.Uint32(r.data[6:]))
			case 0x0205: // BOOLERR
				if len(r.data) < 8 {
					return out, ErrMalformed
				}
				if r.data[7] == 0 {
					cell.Kind = Boolean
					cell.Bool = r.data[6] != 0
				} else {
					cell.Kind = Error
					cell.Text = excelError(r.data[6])
				}
			case 0x0006: // FORMULA (BIFF5/7/8)
				if len(r.data) < 20 {
					return out, ErrMalformed
				}
				// 公式 token 可能跨 CONTINUE，推进索引越过公式续段（若存在）。
				_, last := continued(rs, i)
				i = last
				cell.Formula = true
				if r.data[12] == 0xff && r.data[13] == 0xff {
					switch r.data[6] {
					case 0:
						cell.Kind = Text
						isPendingStr = true
					case 1:
						cell.Kind = Boolean
						cell.Bool = r.data[8] != 0
					case 2:
						cell.Kind = Error
						cell.Text = excelError(r.data[8])
					case 3:
						// MS-XLS 2.5.133：0x03 表示公式求值结果为空字符串 ""。
						cell.Kind = Empty
					default:
						cell.Kind = Empty
					}
				} else {
					cell.Kind = Number
					cell.Number = math.Float64frombits(binary.LittleEndian.Uint64(r.data[6:]))
				}
			case 0x0204: // LABEL (BIFF5/7/8)
				parts, last := continued(rs, i)
				parts[0] = parts[0][6:]
				s := segmentsReader(parts)
				var value string
				var err error
				if biff >= 8 {
					value, err = s.unicodeString()
				} else {
					n, e := s.u16()
					if e != nil {
						err = e
					} else {
						value, err = s.byteString(int(n), codePage)
					}
				}
				if err != nil {
					return out, err
				}
				cell.Kind, cell.Text = Text, value
				i = last
			case 0x00d6: // RSTRING (BIFF5/7/8 富文本字符串单元格)
				parts, last := continued(rs, i)
				parts[0] = parts[0][6:]
				s := segmentsReader(parts)
				var value string
				var err error
				if biff >= 8 {
					value, err = s.unicodeStringNoExt()
				} else {
					n, e := s.u16()
					if e != nil {
						err = e
					} else {
						value, err = s.byteString(int(n), codePage)
					}
				}
				if err != nil {
					return out, err
				}
				cell.Kind, cell.Text = Text, value
				i = last
			}

			if e := add(cell); e != nil {
				return out, e
			}
			if isPendingStr {
				if idx, ok := positions[cell.Row*256+cell.Column]; ok {
					pending = idx
				}
			}
		case 0x00bd: // MULRK
			flushPending()
			if len(r.data) < 12 || (len(r.data)-6)%6 != 0 {
				return out, ErrMalformed
			}
			row := int(binary.LittleEndian.Uint16(r.data))
			first := int(binary.LittleEndian.Uint16(r.data[2:]))
			last := int(binary.LittleEndian.Uint16(r.data[len(r.data)-2:]))
			n := (len(r.data) - 6) / 6
			if last-first+1 != n {
				return out, ErrMalformed
			}
			for j := 0; j < n; j++ {
				xf := int(binary.LittleEndian.Uint16(r.data[4+j*6:]))
				if e := add(Cell{
					Row:    row,
					Column: first + j,
					Kind:   Number,
					Number: DecodeRK(binary.LittleEndian.Uint32(r.data[6+j*6:])),
					Format: xfFormat(xfs, xf),
				}); e != nil {
					return out, e
				}
			}
		case 0x0007, 0x0207: // STRING (公式字符串结果)
			segs, last := continued(rs, i)
			i = last
			if pending < 0 {
				// 对齐 LibreOffice：忽略孤立的 STRING 记录。
				continue
			}
			s := segmentsReader(segs)
			var text string
			var err error
			if r.id == 0x0007 {
				n, e := s.u8()
				if e != nil {
					err = e
				} else {
					text, err = s.byteString(int(n), codePage)
				}
			} else if biff >= 8 {
				text, err = s.unicodeString()
			} else {
				n, e := s.u16()
				if e != nil {
					err = e
				} else {
					text, err = s.byteString(int(n), codePage)
				}
			}
			if err != nil {
				return out, err
			}
			out.Cells[pending].Text = text
			pending = -1
		case 0x0002: // BIFF2 INTEGER
			flushPending()
			if len(r.data) >= 9 {
				if e := add(Cell{
					Row:    int(binary.LittleEndian.Uint16(r.data)),
					Column: int(binary.LittleEndian.Uint16(r.data[2:])),
					Kind:   Number,
					Number: float64(binary.LittleEndian.Uint16(r.data[7:])),
				}); e != nil {
					return out, e
				}
			}
		case 0x0003: // BIFF2 NUMBER
			flushPending()
			if len(r.data) >= 15 {
				if e := add(Cell{
					Row:    int(binary.LittleEndian.Uint16(r.data)),
					Column: int(binary.LittleEndian.Uint16(r.data[2:])),
					Kind:   Number,
					Number: math.Float64frombits(binary.LittleEndian.Uint64(r.data[7:])),
				}); e != nil {
					return out, e
				}
			}
		case 0x0004: // BIFF2 LABEL
			flushPending()
			if len(r.data) >= 8 {
				n := int(r.data[7])
				if 8+n <= len(r.data) {
					if e := add(Cell{
						Row:    int(binary.LittleEndian.Uint16(r.data)),
						Column: int(binary.LittleEndian.Uint16(r.data[2:])),
						Kind:   Text,
						Text:   decodeCodePage(r.data[8:8+n], codePage),
					}); e != nil {
						return out, e
					}
				}
			}
		case 0x0005: // BIFF2 BOOLERR
			flushPending()
			if len(r.data) >= 9 {
				cell := Cell{
					Row:    int(binary.LittleEndian.Uint16(r.data)),
					Column: int(binary.LittleEndian.Uint16(r.data[2:])),
				}
				if r.data[8] == 0 {
					cell.Kind = Boolean
					cell.Bool = r.data[7] != 0
				} else {
					cell.Kind = Error
					cell.Text = excelError(r.data[7])
				}
				if e := add(cell); e != nil {
					return out, e
				}
			}
		case 0x0206, 0x0406: // BIFF3/BIFF4 FORMULA
			flushPending()
			if len(r.data) >= 14 {
				row := int(binary.LittleEndian.Uint16(r.data))
				col := int(binary.LittleEndian.Uint16(r.data[2:]))
				xf := int(binary.LittleEndian.Uint16(r.data[4:]))
				cell := Cell{Row: row, Column: col, Format: xfFormat(xfs, xf), Formula: true}
				isPendingStr := false
				if r.data[12] == 0xff && r.data[13] == 0xff {
					switch r.data[6] {
					case 0:
						cell.Kind = Text
						isPendingStr = true
					case 1:
						cell.Kind = Boolean
						cell.Bool = r.data[8] != 0
					case 2:
						cell.Kind = Error
						cell.Text = excelError(r.data[8])
					default:
						cell.Kind = Empty
					}
				} else {
					cell.Kind = Number
					cell.Number = math.Float64frombits(binary.LittleEndian.Uint64(r.data[6:]))
				}
				if e := add(cell); e != nil {
					return out, e
				}
				if isPendingStr {
					if idx, ok := positions[cell.Row*256+cell.Column]; ok {
						pending = idx
					}
				}
			}
		default:
			// 对齐 LibreOffice read.cxx：工作表分派只处理关注的记录，
			// 打印机设置 (0x004D PLS) 及续段、视图、页眉页脚、绘图、校验、
			// 公式辅助记录 (SHRFMLA/ARRAY/TABLE) 等均按已知长度安全越过。
		}
	}
	flushPending()
	if !ended {
		return out, ErrMalformed
	}
	return out, nil
}

func isBOF(id uint16) bool {
	return id == 0x0009 || id == 0x0209 || id == 0x0409 || id == 0x0809
}

func skipSubstream(ctx context.Context, rs []record, start int) (int, error) {
	depth := 0
	for i := start; i < len(rs); i++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if isBOF(rs[i].id) {
			depth++
			if depth > 64 {
				return 0, ErrLimit
			}
		} else if rs[i].id == 0x000a {
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return 0, ErrMalformed
}

func DecodeRK(v uint32) float64 {
	var f float64
	if v&2 != 0 {
		f = float64(int32(v) >> 2)
	} else {
		f = math.Float64frombits(uint64(v&^uint32(3)) << 32)
	}
	if v&1 != 0 {
		f /= 100
	}
	return f
}

func excelError(code byte) string {
	switch code {
	case 0:
		return "#NULL!"
	case 7:
		return "#DIV/0!"
	case 15:
		return "#VALUE!"
	case 23:
		return "#REF!"
	case 29:
		return "#NAME?"
	case 36:
		return "#NUM!"
	case 42:
		return "#N/A"
	default:
		return "#VALUE!"
	}
}
