package config

import (
	"log"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// Config 定义服务端口、文件存储目录与数据库路径。
type Config struct {
	Server struct {
		Port string `yaml:"port"`
	} `yaml:"server"`
	Paths struct {
		FilesPath string `yaml:"files_path"`
	} `yaml:"paths"`
	Database struct {
		Path string `yaml:"path"`
	} `yaml:"database"`
}

var Conf = &Config{}

// Init 加载配置文件：优先使用显式路径或 CONFIG_PATH 环境变量，
// 否则依次查找 ./config.yaml 与 ./configs/config.yaml；缺失时使用默认值。
func Init(customPath ...string) {
	*Conf = Config{}

	var candidates []string
	if len(customPath) > 0 && customPath[0] != "" {
		candidates = append(candidates, customPath[0])
	} else if envPath := os.Getenv("CONFIG_PATH"); envPath != "" {
		candidates = append(candidates, envPath)
	} else {
		candidates = []string{"config.yaml", filepath.Join("configs", "config.yaml")}
	}

	loaded := false
	for _, path := range candidates {
		yamlFile, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if err = yaml.Unmarshal(yamlFile, Conf); err != nil {
			log.Fatalf("配置文件 %s 格式错误：%v", path, err)
		}
		loaded = true
		break
	}
	if !loaded && len(candidates) == 1 {
		log.Fatalf("无法读取指定的配置文件 %s", candidates[0])
	}

	if Conf.Server.Port == "" {
		Conf.Server.Port = "8080"
	}
	if Conf.Paths.FilesPath == "" {
		Conf.Paths.FilesPath = "./files"
	}
	// 容器可通过环境变量将主库和 WAL 文件放到同一个挂载目录。
	if path := os.Getenv("SEARCH_EXCEL_DATABASE_PATH"); path != "" {
		Conf.Database.Path = path
	} else if Conf.Database.Path == "" {
		Conf.Database.Path = "./data.db"
	}
	// 索引与下载统一使用绝对路径，兼容 files 指向其他目录的符号链接。
	filesPath, err := filepath.Abs(Conf.Paths.FilesPath)
	if err != nil {
		log.Fatalf("上传目录设置无效：%v", err)
	}
	Conf.Paths.FilesPath = filesPath
	if err := os.MkdirAll(Conf.Paths.FilesPath, 0755); err != nil {
		log.Printf("提示：上传目录暂时不可写（%s）：%v", Conf.Paths.FilesPath, err)
	} else if resolved, err := filepath.EvalSymlinks(Conf.Paths.FilesPath); err == nil {
		// WalkDir 不遍历作为根路径的符号链接，使用实际目录保证重建也能扫描。
		Conf.Paths.FilesPath = resolved
	}
	if err := os.MkdirAll(filepath.Dir(Conf.Database.Path), 0755); err != nil {
		log.Fatalf("无法准备数据库目录：%v", err)
	}
	log.Println("配置加载完成。")
}
