package config

import (
	"log"
	"os"

	"gopkg.in/yaml.v3"
)

// Config 結構體保持不變
type Config struct {
	Server struct {
		Port string `yaml:"port"`
	} `yaml:"server"`
	Paths struct {
		FilesPath       string `yaml:"files_path"`
		LibreofficePath string `yaml:"libreoffice_path"`
	} `yaml:"paths"`
	Database struct {
		Path string `yaml:"path"`
	} `yaml:"database"`
}

var Conf = &Config{}

// Init 函數現在會結合設定檔和環境變數
func Init() {
	// 1. 讀取 yaml 檔案
	yamlFile, err := os.ReadFile("config.yaml")
	if err != nil {
		log.Fatalf("config.yaml read err: %v", err)
	}

	err = yaml.Unmarshal(yamlFile, Conf)
	if err != nil {
		log.Fatalf("config.yaml unmarshal err: %v", err)
	}

	// 2. 【核心變更】檢查環境變數，並用它覆蓋設定檔中的路徑
	// 這使得 Docker 環境中的設定優先於本地開發的設定
	envPath := os.Getenv("SOFFICE_PATH")
	if envPath != "" {
		log.Printf("發現 SOFFICE_PATH 環境變數，將使用此路徑: %s", envPath)
		Conf.Paths.LibreofficePath = envPath
	}

	log.Println("Configuration loaded successfully.")
}
