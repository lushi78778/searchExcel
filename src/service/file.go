package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/sse"
)

var ErrBusy = errors.New("正在处理其他文件，请等待当前任务结束后再试")

type FileService struct {
	indexer *IndexerService
	broker  *sse.Broker
	ctx     context.Context
	worker  fileWorker
	publish sync.Mutex
}

var (
	activeJobs   sync.WaitGroup
	jobsMu       sync.Mutex
	jobsStopping bool
)

func WaitForJobs() {
	jobsMu.Lock()
	jobsStopping = true
	jobsMu.Unlock()
	activeJobs.Wait()
}

func NewFileService(is *IndexerService, b *sse.Broker) *FileService {
	ctx := context.Background()
	if is != nil {
		ctx = is.ctx
	}
	if b == nil {
		b = sse.GetBroker()
	}
	return &FileService{indexer: is, broker: b, ctx: ctx}
}

func (s *FileService) SetContext(ctx context.Context) {
	s.ctx = ctx
}

// UseFileWorkers 在 HTTP 服务开始接收请求前启用文件处理子进程。
func (s *FileService) UseFileWorkers(executable string, diagnosticFile *os.File) {
	s.worker = fileWorker{executable: executable, stderr: diagnosticFile}
	if s.indexer != nil {
		s.indexer.worker = s.worker
	}
}

func (s *FileService) startJob(dir string, rebuild, readAll bool, known []string, skipped int) error {
	if err := s.enterJob(); err != nil {
		return err
	}
	go func() {
		defer activeJobs.Done()
		s.processDirectoryWithMode(dir, rebuild, readAll, known, skipped)
	}()
	return nil
}

func (s *FileService) enterJob() error {
	return EnterJob(s.ctx)
}

func EnterJob(ctx context.Context) error {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	if jobsStopping || (ctx != nil && ctx.Err() != nil) {
		return context.Canceled
	}
	activeJobs.Add(1)
	return nil
}

func LeaveJob() {
	activeJobs.Done()
}

func (s *FileService) fail(err error) {
	s.broker.Notify(sse.ProgressUpdate{Step: "error", Level: "error", Message: err.Error()})
}

func (s *FileService) RebuildIndex() error {
	return s.rebuildIndex(false)
}

// RebuildAll 强制重读原件，覆盖大小和修改时间相同的文件替换。
func (s *FileService) RebuildAll() error {
	return s.rebuildIndex(true)
}

func (s *FileService) rebuildIndex(readAll bool) error {
	if !s.broker.TryStart("正在重新整理已上传文件，请稍候…") {
		return ErrBusy
	}
	if err := s.startJob(config.Conf.Paths.FilesPath, true, readAll, nil, 0); err != nil {
		s.fail(err)
		return err
	}
	return nil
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
	if err = s.enterJob(); err != nil {
		return err
	}
	defer activeJobs.Done()
	root := config.Conf.Paths.FilesPath
	if err = os.MkdirAll(root, 0755); err != nil {
		return fmt.Errorf("资料目录无法写入，请将程序解压到有写入权限的目录后重试：%w", err)
	}
	name := filepath.Base(strings.ReplaceAll(file.Filename, "\\", "/"))
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if len([]rune(stem)) > 20 {
		stem = string([]rune(stem)[:20])
	}
	stem = strings.ReplaceAll(stem, "*", "_")
	dest, err = os.MkdirTemp(root, ".导入-"+stem+"-")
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
	copied, copyErr := io.Copy(out, io.LimitReader(input, MaxUploadBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("文件保存失败：%w", copyErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if copied > MaxUploadBytes {
		return errors.New("文件超过 512 MB，请拆分后再上传")
	}
	log.Printf("接收导入：批次=%q 文件=%q 字节=%d", filepath.Base(dest), name, copied)
	s.broker.Notify(sse.ProgressUpdate{
		Step:    "extracting",
		Message: fmt.Sprintf("正在递归解压（最多 %d 个任务），请稍候…", workerCount("EXTRACT_WORKERS", 8)),
	})
	paths, skipped, err := s.extractUpload(saved, dest)
	if err != nil {
		return err
	}
	if err = os.Remove(saved); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("无法清理上传压缩包：%w", err)
	}
	published := filepath.Join(root, strings.TrimPrefix(filepath.Base(dest), "."))
	if err = publishUpload(dest, published, paths); err != nil {
		return err
	}
	dest = published
	log.Printf("解压完成：批次=%q Excel=%d 跳过=%d", filepath.Base(dest), len(paths), skipped)
	return s.startJob(dest, false, false, paths, skipped)
}

func publishUpload(stage, dest string, paths []string) error {
	for i, path := range paths {
		rel, err := filepath.Rel(stage, path)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			return fmt.Errorf("解压结果包含批次目录之外的文件：%q", path)
		}
		paths[i] = filepath.Join(dest, rel)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = os.ErrExist
		}
		return fmt.Errorf("导入批次目录无法发布：%w", err)
	}
	if err := os.Rename(stage, dest); err != nil {
		return fmt.Errorf("导入批次目录无法发布：%w", err)
	}
	return nil
}

func (s *FileService) extractUpload(path, dest string) ([]string, int, error) {
	if s.worker.executable == "" {
		return extractExcelPaths(path, dest, &ArchiveBudget{broker: s.broker, ctx: s.ctx, privateBatch: true})
	}
	var paths []string
	result, err := s.worker.run(s.ctx, workerRequest{Operation: "extract", Source: path, Output: dest}, func(frame workerFrame) error {
		if update := frame.ArchiveProgress; update != nil {
			if update.Step == "" {
				s.broker.Log(update.Level, update.Message)
			} else {
				s.broker.Notify(*update)
			}
		}
		paths = append(paths, frame.ExtractedPaths...)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return paths, result.ArchiveSkipped, nil
}

// ProcessDirectory 索引目录下的原始表格，遇到系统错误时尝试隔离新批次。
func (s *FileService) ProcessDirectory(dir string, rebuild bool, known ...string) {
	s.processDirectory(dir, rebuild, known, 0)
}

func (s *FileService) processDirectory(dir string, rebuild bool, known []string, skipped int) {
	s.processDirectoryWithMode(dir, rebuild, false, known, skipped)
}

func (s *FileService) processDirectoryWithMode(dir string, rebuild, readAll bool, known []string, skipped int) {
	log.Printf("开始整理：目录=%q 重建=%t", dir, rebuild)
	var err error
	if s.indexer != nil {
		err = s.indexer.indexDirectory(dir, rebuild, readAll, known, skipped, s.worker)
	}
	if err != nil {
		if !rebuild && !errors.Is(err, context.Canceled) {
			failed := filepath.Join(config.Conf.Paths.FilesPath, ".failed")
			if mkdirErr := os.MkdirAll(failed, 0755); mkdirErr == nil {
				if moveErr := os.Rename(dir, filepath.Join(failed, filepath.Base(dir))); moveErr != nil {
					log.Printf("无法隔离失败批次：%v", moveErr)
				}
			}
		}
		s.fail(err)
		log.Printf("导入失败：批次=%q 重建=%t 错误=%v", filepath.Base(dir), rebuild, err)
		return
	}
	log.Printf("导入完成：批次=%q 重建=%t", filepath.Base(dir), rebuild)
}
