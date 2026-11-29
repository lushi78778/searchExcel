package config

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// Config 定义服务端口、文件目录和数据库配置。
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

// Init 读取配置，并使用环境变量覆盖本机工具路径。
func Init() {
	// 读取项目根目录下的配置文件。
	yamlFile, err := os.ReadFile("config.yaml")
	if err != nil {
		log.Fatalf("无法读取 config.yaml： %v", err)
	}

	err = yaml.Unmarshal(yamlFile, Conf)
	if err != nil {
		log.Fatalf("config.yaml 格式错误： %v", err)
	}

	// 环境变量优先；配置路径无效时再尝试自动查找 LibreOffice。
	envPath := os.Getenv("SOFFICE_PATH")
	if envPath != "" {
		log.Printf("使用 SOFFICE_PATH 指定的 LibreOffice： %s", envPath)
		Conf.Paths.LibreofficePath = envPath
	} else if _, err := os.Stat(Conf.Paths.LibreofficePath); err != nil {
		if path, lookupErr := exec.LookPath("soffice"); lookupErr == nil {
			Conf.Paths.LibreofficePath = path
		} else if _, statErr := os.Stat("/Applications/LibreOffice.app/Contents/MacOS/soffice"); statErr == nil {
			Conf.Paths.LibreofficePath = "/Applications/LibreOffice.app/Contents/MacOS/soffice"
		}
	}

	if Conf.Server.Port == "" {
		Conf.Server.Port = "8080"
	}
	if Conf.Paths.FilesPath == "" {
		Conf.Paths.FilesPath = "./files"
	}
	if Conf.Database.Path == "" {
		Conf.Database.Path = "./data.db"
	}
	Conf.Paths.FilesPath, err = filepath.Abs(Conf.Paths.FilesPath)
	if err != nil {
		log.Fatalf("上传目录设置无效：%v", err)
	}
	if err = os.MkdirAll(Conf.Paths.FilesPath, 0755); err != nil {
		log.Printf("上传目录无法创建，请检查文件共享和权限：%v", err)
	}
	log.Println("配置加载完成。")
}
