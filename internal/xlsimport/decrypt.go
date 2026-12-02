// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
//
// 默认工作簿保护密码 ("VelvetSweatshop") 验证与解密参考：
// LibreOffice sc/source/filter/excel/xicontent.cxx (XclImpDecryptHelper / XclImpBiff8StdDecrypter / XclImpBiff8CryptoAPIDecrypter)
// 及 xistream.cxx (XclImpStream 记录级解密规则)。
package xlsimport

import (
	"bytes"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha1"
	"encoding/binary"
	"unicode/utf16"
)

const (
	defaultXLSPassword = "VelvetSweatshop"
	rc4BlockSize       = 1024
)

type biffDecrypter interface {
	decryptAt(absPos int, src []byte) []byte
}

func defaultPasswordUTF16LE() []byte {
	units := utf16.Encode([]rune(defaultXLSPassword))
	out := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(out[i*2:], u)
	}
	return out
}

// tryDefaultDecrypter 尝试使用 Excel 内置默认保护密码 "VelvetSweatshop" 解锁 FILEPASS (0x002F)。
// 仅当密码学校验值完全匹配时返回解密器；若工作簿设置了用户自定义打开密码则返回 nil。
func tryDefaultDecrypter(filepass []byte, biff int) biffDecrypter {
	if biff < 8 || len(filepass) < 6 {
		return nil
	}
	encType := binary.LittleEndian.Uint16(filepass[0:2])
	if encType != 0x0001 {
		return nil
	}
	vMajor := binary.LittleEndian.Uint16(filepass[2:4])
	vMinor := binary.LittleEndian.Uint16(filepass[4:6])
	if vMajor == 1 && vMinor == 1 && len(filepass) >= 54 {
		return newStdRC4Decrypter(filepass[6:22], filepass[22:38], filepass[38:54])
	}
	if vMajor >= 2 && vMajor <= 4 && vMinor == 2 && len(filepass) >= 14 {
		return newCryptoAPIDecrypter(filepass[6:])
	}
	return nil
}

// stdRC4Decrypter 对应 LibreOffice XclImpBiff8StdDecrypter (MS-OFFCRYPTO 2.3.6.2)。
type stdRC4Decrypter struct {
	baseKey [5]byte
}

func newStdRC4Decrypter(docID, encVerifier, encVerifierHash []byte) biffDecrypter {
	pwHash := md5.Sum(defaultPasswordUTF16LE())
	var buf [336]byte
	for i := 0; i < 16; i++ {
		copy(buf[i*21:], pwHash[:5])
		copy(buf[i*21+5:], docID[:16])
	}
	h1 := md5.Sum(buf[:])
	d := &stdRC4Decrypter{}
	copy(d.baseKey[:], h1[:5])

	cipher0 := d.blockCipher(0)
	var plainVerifier [16]byte
	var plainHash [16]byte
	cipher0.XORKeyStream(plainVerifier[:], encVerifier[:16])
	cipher0.XORKeyStream(plainHash[:], encVerifierHash[:16])
	check := md5.Sum(plainVerifier[:])
	if !bytes.Equal(check[:], plainHash[:]) {
		return nil
	}
	return d
}

func (d *stdRC4Decrypter) blockCipher(block uint32) *rc4.Cipher {
	var keyInput [9]byte
	copy(keyInput[:5], d.baseKey[:])
	binary.LittleEndian.PutUint32(keyInput[5:], block)
	digest := md5.Sum(keyInput[:])
	c, _ := rc4.NewCipher(digest[:])
	return c
}

func (d *stdRC4Decrypter) decryptAt(absPos int, src []byte) []byte {
	return decryptRC4Blocks(absPos, src, d.blockCipher)
}

// cryptoAPIDecrypter 对应 LibreOffice XclImpBiff8CryptoAPIDecrypter (MS-OFFCRYPTO 2.3.5.2)。
type cryptoAPIDecrypter struct {
	h0        [20]byte
	keyLen    int
	zeroPad40 bool
}

func newCryptoAPIDecrypter(payload []byte) biffDecrypter {
	// EncryptionHeader: Flags(4) + HeaderSize(4) + HeaderBytes(HeaderSize) + EncryptionVerifier(...)
	if len(payload) < 8 {
		return nil
	}
	headerSize := int(binary.LittleEndian.Uint32(payload[4:8]))
	if headerSize < 32 || 8+headerSize > len(payload) {
		return nil
	}
	hdr := payload[8 : 8+headerSize]
	algID := binary.LittleEndian.Uint32(hdr[8:12])
	algIDHash := binary.LittleEndian.Uint32(hdr[12:16])
	keyBits := int(binary.LittleEndian.Uint32(hdr[16:20]))
	if algID != 0 && algID != 0x00006801 {
		return nil
	}
	if algIDHash != 0 && algIDHash != 0x00008004 {
		return nil
	}
	if keyBits == 0 {
		keyBits = 40
	}
	if keyBits < 40 || keyBits > 128 || keyBits%8 != 0 {
		return nil
	}
	verifier := payload[8+headerSize:]
	if len(verifier) < 40 {
		return nil
	}
	saltSize := int(binary.LittleEndian.Uint32(verifier[0:4]))
	if saltSize != 16 || len(verifier) < 4+16+16+4+20 {
		return nil
	}
	salt := verifier[4:20]
	encVerifier := verifier[20:36]
	hashSize := int(binary.LittleEndian.Uint32(verifier[36:40]))
	if hashSize != 20 || len(verifier) < 40+20 {
		return nil
	}
	encVerifierHash := verifier[40:60]

	h := sha1.New()
	h.Write(salt)
	h.Write(defaultPasswordUTF16LE())
	var h0 [20]byte
	copy(h0[:], h.Sum(nil))

	for _, pad40 := range []bool{false, true} {
		if pad40 && keyBits != 40 {
			continue
		}
		cand := &cryptoAPIDecrypter{h0: h0, keyLen: keyBits / 8, zeroPad40: pad40}
		c0 := cand.blockCipher(0)
		var plainVerifier [16]byte
		var plainHash [20]byte
		c0.XORKeyStream(plainVerifier[:], encVerifier)
		c0.XORKeyStream(plainHash[:], encVerifierHash)
		check := sha1.Sum(plainVerifier[:])
		if bytes.Equal(check[:], plainHash[:]) {
			return cand
		}
	}
	return nil
}

func (d *cryptoAPIDecrypter) blockCipher(block uint32) *rc4.Cipher {
	h := sha1.New()
	h.Write(d.h0[:])
	var blk [4]byte
	binary.LittleEndian.PutUint32(blk[:], block)
	h.Write(blk[:])
	digest := h.Sum(nil)
	var key []byte
	if d.zeroPad40 {
		key = make([]byte, 16)
		copy(key[:5], digest[:5])
	} else {
		key = digest[:d.keyLen]
	}
	c, _ := rc4.NewCipher(key)
	return c
}

func (d *cryptoAPIDecrypter) decryptAt(absPos int, src []byte) []byte {
	return decryptRC4Blocks(absPos, src, d.blockCipher)
}

func decryptRC4Blocks(absPos int, src []byte, makeCipher func(uint32) *rc4.Cipher) []byte {
	if len(src) == 0 {
		return src
	}
	out := make([]byte, len(src))
	pos := 0
	var curBlock uint32 = ^uint32(0)
	var cipher *rc4.Cipher
	var discard [rc4BlockSize]byte

	for pos < len(src) {
		streamPos := absPos + pos
		block := uint32(streamPos / rc4BlockSize)
		inBlock := streamPos % rc4BlockSize
		if block != curBlock {
			cipher = makeCipher(block)
			if inBlock > 0 {
				cipher.XORKeyStream(discard[:inBlock], discard[:inBlock])
			}
			curBlock = block
		}
		take := min(len(src)-pos, rc4BlockSize-inBlock)
		cipher.XORKeyStream(out[pos:pos+take], src[pos:pos+take])
		pos += take
	}
	return out
}

// decryptRecords 对齐 LibreOffice XclImpStream 记录级解密规则：
// BOF、FILEPASS、INTERFACEHDR、RRD* 等头部记录保持明文；
// BOUNDSHEET (0x0085) 的前 4 字节 lbPlyPos 偏移保持明文，从第 5 字节开始解密。
func decryptRecords(rs []record, startIdx int, dec biffDecrypter) {
	for i := startIdx; i < len(rs); i++ {
		r := &rs[i]
		if len(r.data) == 0 || isUnencryptedRecord(r.id) {
			continue
		}
		if r.id == 0x0085 {
			if len(r.data) > 4 {
				plain := make([]byte, len(r.data))
				copy(plain[:4], r.data[:4])
				copy(plain[4:], dec.decryptAt(r.offset+4+4, r.data[4:]))
				r.data = plain
			}
			continue
		}
		r.data = dec.decryptAt(r.offset+4, r.data)
	}
}

// EncryptDefaultStdRC4Stream 将明文 BIFF8 记录流（在首条 BOF 后插入 FILEPASS）使用默认保护密码 "VelvetSweatshop" 加密，供测试与验证使用。
func EncryptDefaultStdRC4Stream(plainStream []byte, docID [16]byte, plainVerifier [16]byte) ([]byte, error) {
	pwHash := md5.Sum(defaultPasswordUTF16LE())
	var kbuf [336]byte
	for i := 0; i < 16; i++ {
		copy(kbuf[i*21:], pwHash[:5])
		copy(kbuf[i*21+5:], docID[:])
	}
	h1 := md5.Sum(kbuf[:])
	dec := &stdRC4Decrypter{}
	copy(dec.baseKey[:], h1[:5])

	verifierHash := md5.Sum(plainVerifier[:])
	c0 := dec.blockCipher(0)
	var encVerifier [16]byte
	var encVerifierHash [16]byte
	c0.XORKeyStream(encVerifier[:], plainVerifier[:])
	c0.XORKeyStream(encVerifierHash[:], verifierHash[:])

	fp := make([]byte, 54)
	binary.LittleEndian.PutUint16(fp[0:2], 1)
	binary.LittleEndian.PutUint16(fp[2:4], 1)
	binary.LittleEndian.PutUint16(fp[4:6], 1)
	copy(fp[6:22], docID[:])
	copy(fp[22:38], encVerifier[:])
	copy(fp[38:54], encVerifierHash[:])

	rs, err := SplitRecords(plainStream)
	if err != nil {
		return nil, err
	}
	// 构建带 FILEPASS (位于 rs[0] BOF 之后) 的新流并校正 BOUNDSHEET 偏移。
	fpRecLen := 4 + len(fp)
	var withFP []byte
	for idx, r := range rs {
		data := append([]byte(nil), r.data...)
		if r.id == 0x0085 && len(data) >= 4 {
			off := binary.LittleEndian.Uint32(data[:4])
			binary.LittleEndian.PutUint32(data[:4], off+uint32(fpRecLen))
		}
		hdr := make([]byte, 4)
		binary.LittleEndian.PutUint16(hdr[0:2], r.id)
		binary.LittleEndian.PutUint16(hdr[2:4], uint16(len(data)))
		withFP = append(withFP, hdr...)
		withFP = append(withFP, data...)
		if idx == 0 {
			fpHdr := make([]byte, 4)
			binary.LittleEndian.PutUint16(fpHdr[0:2], 0x002f)
			binary.LittleEndian.PutUint16(fpHdr[2:4], uint16(len(fp)))
			withFP = append(withFP, fpHdr...)
			withFP = append(withFP, fp...)
		}
	}
	encRS, err := SplitRecords(withFP)
	if err != nil {
		return nil, err
	}
	decryptRecords(encRS, 2, dec)
	var out []byte
	for _, r := range encRS {
		hdr := make([]byte, 4)
		binary.LittleEndian.PutUint16(hdr[0:2], r.id)
		binary.LittleEndian.PutUint16(hdr[2:4], uint16(len(r.data)))
		out = append(out, hdr...)
		out = append(out, r.data...)
	}
	return out, nil
}

func isUnencryptedRecord(id uint16) bool {
	if isBOF(id) {
		return true
	}
	switch id {
	case 0x002f, 0x00e1, 0x005c, 0x0138, 0x0194, 0x0195, 0x0196:
		return true
	}
	return false
}
