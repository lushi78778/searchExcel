package main

import (
	"context"
	"flag"
	"log"
	"os"

	"github.com/lushi78778/searchExcel/src/app"
	"github.com/lushi78778/searchExcel/src/service"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == service.FileWorkerFlag {
		service.ApplyAdaptiveMemoryLimit(true)
		if err := service.RunFileWorker(os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	configPath := flag.String("config", "", "配置文件路径（默认依次查找 ./config.yaml 与 ./configs/config.yaml）")
	flag.Parse()
	app.Run(context.Background(), *configPath)
}
