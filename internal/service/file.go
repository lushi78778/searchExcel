package service

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"searchExcel/internal/config"
	"searchExcel/internal/sse"
)

var ErrBusy = errors.New("正在处理其他文件，请等待当前任务结束后再试")

const MaxUploadBytes int64 = 512 << 20
const maxExpandedBytes int64 = 2 << 30

type FileService struct {
	indexer *IndexerService
	broker  *sse.Broker
	ctx     context.Context
}

var activeJobs sync.WaitGroup
var jobsMu sync.Mutex
var jobsStopping bool

func WaitForJobs() { jobsMu.Lock(); jobsStopping = true; jobsMu.Unlock(); activeJobs.Wait() }
func NewFileService(is *IndexerService, b *sse.Broker) *FileService {
	ctx := context.Background()
	if is != nil {
		ctx = is.ctx
	}
	return &FileService{indexer: is, broker: b, ctx: ctx}
}
func (s *FileService) startJob(dir string, rebuild bool) error {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	if jobsStopping || s.ctx.Err() != nil {
		return context.Canceled
	}
	activeJobs.Add(1)
	go func() { defer activeJobs.Done(); s.processDirectory(dir, rebuild) }()
	return nil
}

func (s *FileService) fail(err error) {
	s.broker.Notify(sse.ProgressUpdate{Step: "error", Level: "error", Message: err.Error()})
}
func (s *FileService) ClearAllFiles() error {
	entries, err := os.ReadDir(config.Conf.Paths.FilesPath)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".keep" || entry.Name() == ".DS_Store" {
			continue
		}
		if err = os.RemoveAll(filepath.Join(config.Conf.Paths.FilesPath, entry.Name())); err != nil {
			return fmt.Errorf("无法删除「%s」，请检查目录权限：%w", entry.Name(), err)
		}
	}
	return nil
}
func (s *FileService) RebuildIndex() error {
	if !s.broker.TryStart("正在重新整理已上传文件，请稍候…") {
		return ErrBusy
	}
	return s.startJob(config.Conf.Paths.FilesPath, true)
}

// SaveAndUnzip 接收 ZIP，递归提取 Excel 后启动后台整理任务。
func (s *FileService) SaveAndUnzip(file *multipart.FileHeader) (err error) {
	ext := strings.ToLower(filepath.Ext(file.Filename))
	if ext != ".zip" {
		return errors.New("请选择 ZIP 压缩包，Excel 文件请先压缩为 ZIP")
	}
	if file.Size > MaxUploadBytes {
		return errors.New("文件超过 512 MB，请拆分后再上传")
	}
	if !s.broker.TryStart("文件已收到，正在准备处理…") {
		return ErrBusy
	}
	var dest string
	defer func() {
		if err != nil {
			if dest != "" {
				os.RemoveAll(dest)
			}
			s.fail(err)
		}
	}()
	root := config.Conf.Paths.FilesPath
	if err = os.MkdirAll(root, 0755); err != nil {
		return fmt.Errorf("上传目录无法写入，请检查 Docker 文件共享和目录权限：%w", err)
	}
	name := filepath.Base(strings.ReplaceAll(file.Filename, "\\", "/"))
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if len([]rune(stem)) > 50 {
		stem = string([]rune(stem)[:50])
	}
	stem = strings.ReplaceAll(stem, "*", "_")
	dest, err = os.MkdirTemp(root, "导入-"+stem+"-")
	if err != nil {
		return fmt.Errorf("无法创建上传目录，请检查目录权限：%w", err)
	}
	input, err := file.Open()
	if err != nil {
		return errors.New("无法读取上传文件，请重新选择文件")
	}
	defer input.Close()
	saved := filepath.Join(dest, ".upload.zip")
	out, err := os.Create(saved)
	if err != nil {
		return fmt.Errorf("无法保存文件，请检查磁盘空间和目录权限：%w", err)
	}
	_, copyErr := io.Copy(out, io.LimitReader(input, MaxUploadBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("文件保存失败：%w", copyErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if ext == ".zip" {
		s.broker.Notify(sse.ProgressUpdate{Step: "extracting", Message: fmt.Sprintf("正在递归解压（%d 协程），请稍候…", workerCount("EXTRACT_WORKERS", 4, 8))})
		if err = extractExcel(saved, dest); err != nil {
			return err
		}
		os.Remove(saved)
	}
	return s.startJob(dest, false)
}

type archiveBudget struct {
	bytes    int64
	entries  int
	excel    int
	skipped  int
	archives int
}

func extractExcel(path, dest string) error {
	budget := &archiveBudget{}
	if err := extractArchive(path, dest, budget, 0); err != nil {
		return err
	}
	if budget.excel == 0 {
		return errors.New("压缩包及其子文件夹、内嵌 ZIP 中没有 Excel 文件，请确认包含 .xlsx 或 .xls")
	}
	sse.GetBroker().Log("info", fmt.Sprintf("已递归检查 %d 个压缩包，找到 %d 个 Excel，跳过 %d 个其他文件", budget.archives, budget.excel, budget.skipped))
	return nil
}
func extractArchive(path, dest string, budget *archiveBudget, depth int) error {
	if depth > 8 {
		return errors.New("内嵌 ZIP 超过 8 层，请减少压缩层级后上传")
	}
	r, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("无法打开压缩包「%s」，请使用未加密、未损坏的 ZIP", filepath.Base(path))
	}
	defer r.Close()
	budget.archives++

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
	defer drain() // 等待全部写入完成后，才能关闭压缩包或清理失败目录。
	for _, f := range r.File {
		budget.entries++
		if budget.entries > 10000 {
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
			budget.skipped++
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".xlsx" && ext != ".xls" && ext != ".zip" {
			budget.skipped++
			continue
		}
		if f.UncompressedSize64 > uint64(maxExpandedBytes-budget.bytes) {
			return errors.New("递归解压后的总文件超过 2 GB，请拆分压缩包")
		}
		// 分发任务前预占解压额度，复制时再验证实际长度和 ZIP 校验码。
		budget.bytes += int64(f.UncompressedSize64)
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
		go func(f *zip.File, target string) { results <- extractEntry(f, target) }(f, target)
		if ext == ".zip" {
			if err = drain(); err != nil {
				return err
			}
			nested := target + ".解压"
			if err = os.Mkdir(nested, 0755); err != nil {
				return fmt.Errorf("内嵌 ZIP 目录冲突：%w", err)
			}
			if err = extractArchive(target, nested, budget, depth+1); err != nil {
				return err
			}
			if err = os.Remove(target); err != nil {
				return err
			}
		} else {
			budget.excel++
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
	if copyErr != nil || n != int64(f.UncompressedSize64) {
		return errors.New("解压失败，压缩包损坏或文件长度异常，请重新压缩后上传")
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}
func (s *FileService) processDirectory(dir string, rebuild bool) {
	err := s.convertXlsInDir(dir)
	if err == nil {
		err = s.indexer.processAndIndexDirectory(dir, rebuild)
	}
	if err != nil {
		// 保留失败批次供排查，同时避免阻塞其他批次的重新整理。
		if !rebuild && !errors.Is(err, context.Canceled) {
			failed := filepath.Join(config.Conf.Paths.FilesPath, ".failed")
			if mkdirErr := os.MkdirAll(failed, 0755); mkdirErr == nil {
				if moveErr := os.Rename(dir, filepath.Join(failed, filepath.Base(dir))); moveErr != nil {
					log.Printf("无法隔离失败批次：%v", moveErr)
				}
			}
		}
		s.fail(err)
	}
}
func (s *FileService) convertXlsInDir(dir string) error {
	var paths []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != dir && (d.Name() == "__MACOSX" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(path), ".xls") || strings.HasPrefix(d.Name(), "~$") || strings.HasPrefix(d.Name(), "._") {
			return nil
		}
		if marker, readErr := os.ReadFile(path + ".converted"); readErr == nil {
			if _, statErr := os.Stat(filepath.Join(filepath.Dir(path), filepath.Base(string(marker)))); statErr == nil {
				return nil
			}
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil || len(paths) == 0 {
		return err
	}
	if _, err = os.Stat(config.Conf.Paths.LibreofficePath); err != nil {
		return errors.New("旧版 .xls 需要 LibreOffice，请使用 Docker 版，或先把文件另存为 .xlsx")
	}
	started := time.Now()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	workers := min(workerCount("CONVERT_WORKERS", 2, 4), (len(paths)+7)/8)
	jobs := make(chan []string)
	results := make(chan struct {
		n   int
		err error
	}, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range jobs {
				if ctx.Err() != nil {
					return
				}
				err := s.convertXlsBatch(ctx, batch)
				select {
				case results <- struct {
					n   int
					err error
				}{len(batch), err}:
				case <-ctx.Done():
					return
				}
				if err != nil {
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for i := 0; i < len(paths); i += 8 {
			select {
			case jobs <- paths[i:min(i+8, len(paths))]:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()
	completed := 0
	var firstErr error
	s.broker.Notify(sse.ProgressUpdate{Step: "converting", Total: len(paths), Message: fmt.Sprintf("并行转换旧版 Excel（%d 协程），共 %d 个文件…", workers, len(paths))})
	for result := range results {
		if result.err != nil {
			if firstErr == nil {
				firstErr = result.err
				cancel()
			}
			continue
		}
		if firstErr != nil {
			continue
		}
		completed += result.n
		s.broker.Notify(sse.ProgressUpdate{Step: "converting", Total: len(paths), Processed: completed, Message: fmt.Sprintf("并行转换（%d 协程）：已完成 %d / %d 个文件，耗时 %.1f 秒", workers, completed, len(paths), time.Since(started).Seconds())})
	}
	log.Printf("转换阶段：workers=%d files=%d elapsed=%.3fs", workers, len(paths), time.Since(started).Seconds())
	return firstErr
}

// 在本地临时目录分组转换，减少 LibreOffice 启动和宿主机共享目录读写。
func (s *FileService) convertXlsBatch(parent context.Context, paths []string) error {
	work, err := os.MkdirTemp("", "searchExcel-convert-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	outputDir := filepath.Join(work, "output")
	if err = os.Mkdir(outputDir, 0755); err != nil {
		return err
	}
	profile := (&url.URL{Scheme: "file", Path: filepath.Join(work, "profile")}).String()
	args := []string{"-env:UserInstallation=" + profile, "--headless", "--convert-to", "xlsx", "--outdir", outputDir}
	for i, path := range paths {
		if err = parent.Err(); err != nil {
			return err
		}
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		target := filepath.Join(work, fmt.Sprintf("input-%d.xls", i))
		out, err := os.Create(target)
		if err != nil {
			input.Close()
			return err
		}
		_, copyErr := io.Copy(out, input)
		input.Close()
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		args = append(args, target)
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, config.Conf.Paths.LibreofficePath, args...).CombinedOutput()
	if err != nil {
		if parent.Err() != nil {
			return parent.Err()
		}
		log.Printf("LibreOffice 转换错误：%v %s", err, output)
		return fmt.Errorf("「%s」所在批次转换失败或超时，原文件已保留，请另存为 .xlsx 后重试", filepath.Base(paths[0]))
	}
	for i, path := range paths {
		converted := filepath.Join(outputDir, fmt.Sprintf("input-%d.xlsx", i))
		r, err := zip.OpenReader(converted)
		if err != nil {
			return fmt.Errorf("「%s」未生成有效的 Excel，原文件已保留，请另存为 .xlsx 后上传", filepath.Base(path))
		}
		workbook := false
		for _, f := range r.File {
			if f.Name == "xl/workbook.xml" {
				workbook = true
				break
			}
		}
		r.Close()
		if !workbook {
			return fmt.Errorf("「%s」转换结果不完整，原文件已保留", filepath.Base(path))
		}
		final := strings.TrimSuffix(path, filepath.Ext(path)) + ".xlsx"
		if _, err = os.Stat(final); err == nil {
			final = path + ".xlsx"
		}
		input, err := os.Open(converted)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(final, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			input.Close()
			return err
		}
		_, copyErr := io.Copy(out, input)
		input.Close()
		closeErr := out.Close()
		if copyErr != nil {
			os.Remove(final)
			return copyErr
		}
		if closeErr != nil {
			os.Remove(final)
			return closeErr
		}
		if err = os.WriteFile(path+".converted", []byte(filepath.Base(final)), 0644); err != nil {
			return err
		}
	}
	return nil
}
