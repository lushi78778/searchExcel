// internal/config/config.go
package config

import (
	"log"
	"os"

	"gopkg.in/yaml.v3"
)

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

func Init() {
	yamlFile, err := os.ReadFile("config.yaml")
	if err != nil {
		log.Fatalf("config.yaml read err: %v", err)
	}

	err = yaml.Unmarshal(yamlFile, Conf)
	if err != nil {
		log.Fatalf("config.yaml unmarshal err: %v", err)
	}

	log.Println("Configuration loaded successfully.")
}
