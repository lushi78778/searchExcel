package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/xuri/excelize/v2"
)

// 校验 Excelize 行迭代可能吞掉的 XML 解码错误，避免把截断的前缀提交为完整索引。
func validateWorksheetXML(ctx context.Context, path string, book *excelize.File) error {
	const sheetType = "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"
	raw, ok := book.Pkg.Load("[Content_Types].xml")
	if !ok {
		return errors.New("工作簿缺少内容类型清单")
	}
	var manifest struct {
		Override []struct {
			PartName    string `xml:"PartName,attr"`
			ContentType string `xml:"ContentType,attr"`
		}
	}
	decoder := xml.NewDecoder(bytes.NewReader(raw.([]byte)))
	decoder.CharsetReader = book.CharsetReader
	if err := decoder.Decode(&manifest); err != nil {
		return fmt.Errorf("读取工作簿内容类型失败：%w", err)
	}
	var archive *zip.ReadCloser
	defer func() {
		if archive != nil {
			_ = archive.Close()
		}
	}()
	for _, part := range manifest.Override {
		if part.ContentType != sheetType {
			continue
		}
		name := strings.TrimPrefix(part.PartName, "/")
		var err error
		if cached, ok := book.Pkg.Load(name); ok {
			err = checkWorksheetTokens(ctx, bytes.NewReader(cached.([]byte)), book)
		} else {
			// 超过内存阈值的工作表以流方式校验，不把大型 XML 重新读入堆内存。
			if archive == nil {
				archive, err = zip.OpenReader(path)
				if err != nil {
					return err
				}
			}
			var sheet io.ReadCloser
			sheet, err = archive.Open(name)
			if err == nil {
				err = errors.Join(checkWorksheetTokens(ctx, sheet, book), sheet.Close())
			}
		}
		if err != nil {
			// 此时缺失的是工作簿内部部件，外层文件 OpenReader 的系统错误仍原样返回。
			return &inputFileError{cause: fmt.Errorf("工作表 XML 不完整或无法读取（%s）：%w", name, err)}
		}
	}
	return nil
}

func checkWorksheetTokens(ctx context.Context, source io.Reader, book *excelize.File) error {
	decoder := xml.NewDecoder(&contextReader{ctx: ctx, r: source})
	decoder.CharsetReader = book.CharsetReader
	started := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			if !started {
				return errors.New("工作表缺少 XML 根元素")
			}
			return nil
		}
		if err != nil {
			return err
		}
		if element, ok := token.(xml.StartElement); ok && !started {
			if element.Name.Local != "worksheet" {
				return errors.New("工作表 XML 根元素无效")
			}
			started = true
		}
	}
}
