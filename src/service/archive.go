package service

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/lushi78778/searchExcel/src/sse"
)

const (
	MaxUploadBytes   int64 = 512 << 20
	MaxExpandedBytes int64 = 2 << 30
	MaxZipDepth      int   = 8
	MaxZipEntries    int   = 10000
)

// ArchiveBudget 跟踪递归解压过程中的字节总量、条目数与文件统计。
type ArchiveBudget struct {
	Bytes    int64
	Entries  int
	Excel    int
	Skipped  int
	Archives int
	paths    []string
	broker   *sse.Broker
}

func ExtractExcel(path, dest string, broker *sse.Broker) error {
	_, err := extractExcelPaths(path, dest, broker)
	return err
}

func extractExcelPaths(path, dest string, broker *sse.Broker) ([]string, error) {
	budget := &ArchiveBudget{broker: broker}
	if err := ExtractArchive(path, dest, budget, 0); err != nil {
		return nil, err
	}
	if budget.Excel == 0 {
		return nil, errors.New("压缩包及其子文件夹、内嵌 ZIP 中没有 Excel 文件，请确认包含 .xlsx 或 .xls")
	}
	if broker != nil {
		broker.Log("info", fmt.Sprintf("已递归检查 %d 个压缩包，找到 %d 个 Excel，跳过 %d 个其他文件", budget.Archives, budget.Excel, budget.Skipped))
	}
	return budget.paths, nil
}

func ExtractArchive(path, dest string, budget *ArchiveBudget, depth int) error {
	if depth > MaxZipDepth {
		return errors.New("内嵌 ZIP 超过 8 层，请减少压缩层级后上传")
	}
	if budget == nil {
		budget = &ArchiveBudget{}
	}
	r, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("无法打开压缩包「%s」，请使用未加密、未损坏的 ZIP", filepath.Base(path))
	}
	defer r.Close()
	budget.Archives++

	workers := workerCount("EXTRACT_WORKERS", 4, 8)
	results := make(chan error, workers)
	pending := 0
	drain := func() error {
		var first error
		for pending > 0 {
			err := <-results
			pending--
			if first == nil {
				first = err
			}
		}
		return first
	}
	defer drain()

	for _, f := range r.File {
		budget.Entries++
		if budget.Entries > MaxZipEntries {
			return errors.New("压缩包及内嵌 ZIP 合计超过 10000 项，请分成小包上传")
		}
		name := f.Name
		if !utf8.ValidString(name) {
			decoded, err := simplifiedchinese.GB18030.NewDecoder().String(name)
			if err != nil {
				return errors.New("压缩包文件名无法识别，请使用 UTF-8 编码重新压缩")
			}
			name = decoded
		}
		name = strings.ReplaceAll(name, "\\", "/")
		if !filepath.IsLocal(name) || strings.Contains(name, ":") || f.Mode()&os.ModeSymlink != 0 {
			return errors.New("压缩包包含不安全的文件路径，请重新压缩 Excel 文件")
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.Contains(name, "__MACOSX/") || strings.HasPrefix(filepath.Base(name), "._") || strings.HasPrefix(filepath.Base(name), "~$") {
			budget.Skipped++
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".xlsx" && ext != ".xls" && ext != ".zip" {
			budget.Skipped++
			continue
		}
		if f.UncompressedSize64 > uint64(MaxExpandedBytes-budget.Bytes) {
			return errors.New("递归解压后的总文件超过 2 GB，请拆分压缩包")
		}
		// 分发任务前预占解压额度，复制时再验证实际长度和 ZIP 校验码。
		budget.Bytes += int64(f.UncompressedSize64)
		target := filepath.Join(dest, filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return fmt.Errorf("无法创建解压目录：%w", err)
		}
		if pending == workers {
			err := <-results
			pending--
			if err != nil {
				return err
			}
		}
		pending++
		go func(f *zip.File, target, ext string) {
			err := extractEntry(f, target)
			if (ext == ".xls" || ext == ".xlsx") && fileUnavailable(err) {
				warnFileSkipped(budget.broker, target, err)
				// 清理未完成的输出；路径仍留在解压清单，由后续阶段说明跳过原因。
				os.Remove(target)
				err = nil
			}
			results <- err
		}(f, target, ext)
		if ext == ".zip" {
			if err = drain(); err != nil {
				return err
			}
			nested := target + ".解压"
			if err = os.Mkdir(nested, 0755); err != nil {
				return fmt.Errorf("内嵌 ZIP 目录冲突：%w", err)
			}
			if err = ExtractArchive(target, nested, budget, depth+1); err != nil {
				return err
			}
			if err = os.Remove(target); err != nil {
				return err
			}
		} else {
			budget.Excel++
			budget.paths = append(budget.paths, target)
		}
	}
	return drain()
}

func extractEntry(f *zip.File, target string) error {
	src, err := f.Open()
	if err != nil {
		return errors.New("压缩包损坏或已加密，请重新压缩后上传")
	}
	defer src.Close()
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return fmt.Errorf("压缩包中存在重名路径或文件无法保存：%w", err)
	}
	n, copyErr := io.CopyBuffer(dst, io.LimitReader(src, int64(f.UncompressedSize64)+1), make([]byte, 256<<10))
	closeErr := dst.Close()
	if copyErr != nil {
		return fmt.Errorf("解压文件失败：%w", copyErr)
	}
	if n != int64(f.UncompressedSize64) {
		return errors.New("解压失败，压缩包损坏或文件长度异常，请重新压缩后上传")
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}
