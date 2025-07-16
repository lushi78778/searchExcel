package service

import (
	"archive/zip"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"os"
	"os/exec"
	"path/filepath"
	"searchExcel/internal/config"
	"searchExcel/internal/sse"
	"strings"
)

type FileService struct {
	indexer *IndexerService
	broker  *sse.Broker
}

func NewFileService(is *IndexerService, b *sse.Broker) *FileService {
	return &FileService{
		indexer: is,
		broker:  b,
	}
}

func (s *FileService) ClearAllFiles() error {
	dir := config.Conf.Paths.FilesPath
	log.Printf("Clearing all files in directory: %s", dir)
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() {
		if err := d.Close(); err != nil {
			log.Printf("Warning: failed to close directory %s: %v", dir, err)
		}
	}()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." {
			continue
		}
		fullPath := filepath.Join(dir, name)
		log.Printf("Removing: %s", fullPath)
		if err = os.RemoveAll(fullPath); err != nil {
			log.Printf("Warning: failed to remove %s: %v", fullPath, err)
		}
	}
	log.Println("All uploaded files have been cleared.")
	return nil
}

func (s *FileService) RebuildIndex() {
	go s.processDirectory(config.Conf.Paths.FilesPath)
}

func (s *FileService) SaveAndUnzip(file *multipart.FileHeader) error {
	zipFileName := file.Filename
	destDir := filepath.Join(config.Conf.Paths.FilesPath, strings.TrimSuffix(zipFileName, ".zip"))
	if err := os.MkdirAll(destDir, os.ModePerm); err != nil {
		return fmt.Errorf("failed to create destination directory: %w", err)
	}
	tempZipPath := filepath.Join(destDir, zipFileName)
	src, err := file.Open()
	if err != nil {
		return fmt.Errorf("failed to open uploaded file: %w", err)
	}
	defer src.Close()
	dst, err := os.Create(tempZipPath)
	if err != nil {
		return fmt.Errorf("failed to create temp zip file: %w", err)
	}
	if _, err = io.Copy(dst, src); err != nil {
		dst.Close()
		return fmt.Errorf("failed to save temp zip file: %w", err)
	}
	if err := dst.Close(); err != nil {
		return fmt.Errorf("failed to close temp zip file: %w", err)
	}
	r, err := zip.OpenReader(tempZipPath)
	if err != nil {
		return fmt.Errorf("failed to open zip reader: %w", err)
	}
	defer r.Close()
	for _, f := range r.File {
		fpath := filepath.Join(destDir, f.Name)
		if !strings.HasPrefix(fpath, filepath.Clean(destDir)+string(os.PathSeparator)) {
			return fmt.Errorf("illegal file path in zip: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			os.MkdirAll(fpath, os.ModePerm)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(fpath), os.ModePerm); err != nil {
			return err
		}
		outFile, err := os.OpenFile(fpath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode())
		if err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			outFile.Close()
			return err
		}
		_, err = io.Copy(outFile, rc)
		outFile.Close()
		rc.Close()
		if err != nil {
			return err
		}
	}
	os.Remove(tempZipPath)
	log.Printf("File '%s' unzipped. Starting background processing.", zipFileName)
	go s.processDirectory(destDir)
	return nil
}

func (s *FileService) processDirectory(dirPath string) {
	s.broker.Log("INFO", fmt.Sprintf("開始掃描目錄 %s ...", dirPath))
	if err := s.convertXlsInDir(dirPath); err != nil {
		log.Printf("Error during .xls conversion: %v", err)
	}
	s.indexer.processAndIndexDirectory(dirPath)
}

func (s *FileService) convertXlsInDir(dirPath string) error {
	libreofficePath := config.Conf.Paths.LibreofficePath
	if libreofficePath == "" {
		msg := "LibreOffice path not configured. Skipping .xls conversion."
		log.Println(msg)
		s.broker.Log("WARN", msg)
		return nil
	}
	if _, err := os.Stat(libreofficePath); os.IsNotExist(err) {
		msg := fmt.Sprintf("Error: LibreOffice not found at configured path: %s. Skipping .xls conversion.", libreofficePath)
		log.Println(msg)
		s.broker.Log("ERROR", msg)
		return err
	}
	return filepath.WalkDir(dirPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(path, "__MACOSX") || strings.HasPrefix(d.Name(), "._") {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".xls") {
			msg := fmt.Sprintf("正在轉換: %s", d.Name())
			log.Println(msg)
			s.broker.Log("INFO", msg)
			outputDir := filepath.Dir(path)
			cmd := exec.Command(libreofficePath, "--headless", "--convert-to", "xlsx", "--outdir", outputDir, path)
			output, err := cmd.CombinedOutput()
			if err != nil {
				errMsg := fmt.Sprintf("轉換失敗: %s. Error: %v. Output: %s", d.Name(), err, string(output))
				log.Println(errMsg)
				s.broker.Log("ERROR", errMsg)
			} else {
				successMsg := fmt.Sprintf("轉換成功: %s", d.Name())
				log.Println(successMsg)
				s.broker.Log("INFO", successMsg)
				if removeErr := os.Remove(path); removeErr != nil {
					log.Printf("Warning: failed to remove original .xls file %s: %v", path, removeErr)
				}
			}
		}
		return nil
	})
}
