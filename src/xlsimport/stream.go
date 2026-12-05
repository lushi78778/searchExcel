// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
// SPDX-License-Identifier: MPL-2.0
// 许可范围与来源参见 third_party/xlsimport/NOTICE。
//
// 记录流、字符串续段与代码页解码移植参考：LibreOffice xistream.cxx、xicontent.cxx、xltools.cxx。
// 固定来源及 Apache 历史声明见本目录 NOTICE。
package xlsimport

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"unicode/utf16"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/encoding/unicode"
)

var (
	ErrMalformed   = errors.New("XLS 数据损坏或结构无效")
	ErrUnsupported = errors.New("内置转换暂不支持该 XLS 特性")
	ErrLimit       = errors.New("XLS 超出内置转换的资源上限")
)

const (
	maxStreamBytes = 64 << 20
	maxStrings     = 500000
	maxCells       = 2000000
	maxRecords     = 4000000
)

type record struct {
	id     uint16
	data   []byte
	offset int
}

// SplitRecords 按 BIFF 记录头拆分数据流，对齐 LibreOffice XclImpStream 的容错行为：
// 1. 允许单条记录长度不超过剩余流字节（容忍第三方写入器超过 8224 的记录）；
// 2. 在已经读到至少一个 EOF 后，遇到末尾填充、零记录或未清零的扇区尾字节时正常终止。
func SplitRecords(data []byte) ([]record, error) {
	if len(data) > maxStreamBytes {
		return nil, ErrLimit
	}
	var out []record
	seenEOF := false
	for p := 0; p < len(data); {
		if len(data)-p < 4 {
			if seenEOF {
				break
			}
			for _, b := range data[p:] {
				if b != 0 {
					return nil, ErrMalformed
				}
			}
			break
		}
		id := binary.LittleEndian.Uint16(data[p:])
		n := int(binary.LittleEndian.Uint16(data[p+2:]))
		if id == 0 && n == 0 {
			if seenEOF {
				break
			}
			for _, b := range data[p:] {
				if b != 0 {
					return nil, ErrMalformed
				}
			}
			break
		}
		if n > len(data)-p-4 {
			if seenEOF {
				break
			}
			return nil, fmt.Errorf("%w：记录长度无效", ErrMalformed)
		}
		if id == 0x000a {
			seenEOF = true
		}
		out = append(out, record{id: id, data: data[p+4 : p+4+n], offset: p})
		p += 4 + n
		if len(out) > maxRecords {
			return nil, ErrLimit
		}
	}
	return out, nil
}

// segments 对齐 LibreOffice XclImpStream 的 CONTINUE 续段读取机制：
// 元数据（头部、富文本属性、远东音标扩展）跨续段时不消耗编码标志字节；
// 字符串字符数组跨续段时必须读取新段首字节的 bit 0 (EXC_STRF_16BIT) 切换 8/16 位宽度。
type segments struct {
	data     [][]byte
	seg, pos int
}

func (s *segments) skipEmpty() {
	for s.seg < len(s.data) && s.pos >= len(s.data[s.seg]) {
		s.seg++
		s.pos = 0
	}
}

func (s *segments) raw(n int) ([]byte, error) {
	if n < 0 || n > maxStreamBytes {
		return nil, ErrLimit
	}
	if n == 0 {
		return nil, nil
	}
	out := make([]byte, 0, n)
	for len(out) < n {
		s.skipEmpty()
		if s.seg >= len(s.data) {
			return nil, io.ErrUnexpectedEOF
		}
		take := min(n-len(out), len(s.data[s.seg])-s.pos)
		out = append(out, s.data[s.seg][s.pos:s.pos+take]...)
		s.pos += take
	}
	return out, nil
}

func (s *segments) u8() (byte, error) {
	b, e := s.raw(1)
	if e != nil {
		return 0, e
	}
	return b[0], nil
}

func (s *segments) u16() (uint16, error) {
	b, e := s.raw(2)
	if e != nil {
		return 0, e
	}
	return binary.LittleEndian.Uint16(b), nil
}

func (s *segments) u32() (uint32, error) {
	b, e := s.raw(4)
	if e != nil {
		return 0, e
	}
	return binary.LittleEndian.Uint32(b), nil
}

// unicodeString 读取 BIFF8 XLUnicodeRichExtendedString（16 位字符计数）。
// 对齐 LibreOffice XclImpStream::ReadUniStringExtHeader / JumpToNextStringContinue：
// 只关注 bit 0 (16-bit)、bit 2 (FarEast)、bit 3 (RichText)，忽略保留位；
// 续段跳过空段，仅以续段首字节 bit 0 决定字符宽度。
func (s *segments) unicodeString() (string, error) {
	n, e := s.u16()
	if e != nil {
		return "", e
	}
	flags, e := s.u8()
	if e != nil {
		return "", e
	}
	runs := uint16(0)
	extra := uint32(0)
	if flags&0x08 != 0 {
		runs, e = s.u16()
		if e != nil {
			return "", e
		}
	}
	if flags&0x04 != 0 {
		extra, e = s.u32()
		if e != nil {
			return "", e
		}
	}
	text, e := s.readUniChars(int(n), flags&0x01 != 0)
	if e != nil {
		return "", e
	}
	// 富文本属性与远东扩展属性不影响检索文本，准确越过其字节范围。
	skip := uint64(runs)*4 + uint64(extra)
	if skip > maxStreamBytes {
		return "", ErrLimit
	}
	if skip > 0 {
		if _, e = s.raw(int(skip)); e != nil {
			return "", e
		}
	}
	return text, nil
}

// ReadUnicodeSegments 从分段的原始字节切片依次读取指定数量的 BIFF8 Unicode 字符串。
func ReadUnicodeSegments(data [][]byte, count int) ([]string, error) {
	s := segments{data: data}
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		str, err := s.unicodeString()
		if err != nil {
			return nil, err
		}
		out = append(out, str)
	}
	return out, nil
}

// unicodeStringNoExt 读取不含富文本/音标头部的 BIFF8 字符串（如 RSTRING 的正文部分）。
func (s *segments) unicodeStringNoExt() (string, error) {
	n, e := s.u16()
	if e != nil {
		return "", e
	}
	flags, e := s.u8()
	if e != nil {
		return "", e
	}
	return s.readUniChars(int(n), flags&0x01 != 0)
}

func (s *segments) readUniChars(n int, wide bool) (string, error) {
	if n == 0 {
		return "", nil
	}
	units := make([]uint16, 0, n)
	for len(units) < n {
		if s.seg >= len(s.data) {
			return "", io.ErrUnexpectedEOF
		}
		if s.pos >= len(s.data[s.seg]) {
			// 跨入下一个非空 CONTINUE 段，消耗首字节作为新的编码标志。
			s.seg++
			s.pos = 0
			for s.seg < len(s.data) && len(s.data[s.seg]) == 0 {
				s.seg++
			}
			if s.seg >= len(s.data) {
				return "", io.ErrUnexpectedEOF
			}
			wide = s.data[s.seg][0]&0x01 != 0
			s.pos = 1
			if s.pos >= len(s.data[s.seg]) {
				continue
			}
		}
		width := 1
		if wide {
			width = 2
		}
		if len(s.data[s.seg])-s.pos < width {
			return "", ErrMalformed
		}
		value := uint16(s.data[s.seg][s.pos])
		if wide {
			value = binary.LittleEndian.Uint16(s.data[s.seg][s.pos:])
		}
		units = append(units, value)
		s.pos += width
	}
	return string(utf16.Decode(units)), nil
}

func (s *segments) byteString(n int, cp uint16) (string, error) {
	if n == 0 {
		return "", nil
	}
	b, err := s.raw(n)
	if err != nil {
		return "", err
	}
	return decodeCodePage(b, cp), nil
}

func decodeCodePage(raw []byte, cp uint16) string {
	if len(raw) == 0 {
		return ""
	}
	enc := codePageEncoding(cp)
	if enc == nil {
		return string(raw)
	}
	decoded, err := enc.NewDecoder().Bytes(raw)
	if err != nil {
		return string(raw)
	}
	return string(decoded)
}

// codePageEncoding 对齐 LibreOffice XclTools::GetTextEncoding 的常见代码页映射。
func codePageEncoding(cp uint16) encoding.Encoding {
	switch cp {
	case 0, 1252, 32769:
		return charmap.Windows1252
	case 437:
		return charmap.CodePage437
	case 850:
		return charmap.CodePage850
	case 852:
		return charmap.CodePage852
	case 855:
		return charmap.CodePage855
	case 858:
		return charmap.CodePage858
	case 860:
		return charmap.CodePage860
	case 862:
		return charmap.CodePage862
	case 863:
		return charmap.CodePage863
	case 865:
		return charmap.CodePage865
	case 866:
		return charmap.CodePage866
	case 874:
		return charmap.Windows874
	case 932:
		return japanese.ShiftJIS
	case 936:
		return simplifiedchinese.GB18030
	case 949:
		return korean.EUCKR
	case 950:
		return traditionalchinese.Big5
	case 1200:
		return unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)
	case 1201:
		return unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM)
	case 1250:
		return charmap.Windows1250
	case 1251:
		return charmap.Windows1251
	case 1253:
		return charmap.Windows1253
	case 1254:
		return charmap.Windows1254
	case 1255:
		return charmap.Windows1255
	case 1256:
		return charmap.Windows1256
	case 1257:
		return charmap.Windows1257
	case 1258:
		return charmap.Windows1258
	case 10000, 32768:
		return charmap.Macintosh
	case 65001:
		return nil
	default:
		return charmap.Windows1252
	}
}

func continued(rs []record, i int) ([][]byte, int) {
	data := [][]byte{rs[i].data}
	for i+1 < len(rs) && rs[i+1].id == 0x003c {
		i++
		data = append(data, rs[i].data)
	}
	return data, i
}

// ParseSST 对齐 LibreOffice XclImpSst::ReadSst：
// 顺序解析共享字符串表；若文件头声明的 count 略超出实际流尾，保留已解码条目而不中止。
func ParseSST(data [][]byte) ([]string, error) {
	s := segments{data: data}
	if _, e := s.u32(); e != nil {
		return nil, e
	}
	count, e := s.u32()
	if e != nil {
		return nil, e
	}
	if count > maxStrings {
		return nil, ErrLimit
	}
	out := make([]string, 0, min(int(count), 4096))
	chars := 0
	for i := uint32(0); i < count; i++ {
		text, e := s.unicodeString()
		if e != nil {
			if errors.Is(e, io.ErrUnexpectedEOF) && len(out) > 0 {
				break
			}
			return nil, e
		}
		chars += len(text)
		if chars > maxStreamBytes {
			return nil, ErrLimit
		}
		out = append(out, text)
	}
	return out, nil
}
