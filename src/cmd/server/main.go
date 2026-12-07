package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/lushi78778/searchExcel/src/app"
	"github.com/lushi78778/searchExcel/src/service"
)

// 发布构建通过链接参数写入与程序包相同的版本和状态。
var buildVersion, releaseStatus = "dev", "development"

func main() {
	if len(os.Args) > 1 && os.Args[1] == service.FileWorkerFlag {
		service.ApplyAdaptiveMemoryLimit(true)
		if err := service.RunFileWorker(os.Stdin, os.Stdout); err != nil {
			log.Fatalf("文件处理子进程 PID=%d：%v", os.Getpid(), err)
		}
		return
	}
	configPath := flag.String("config", "", "配置文件路径（默认依次查找 ./config.yaml 与 ./configs/config.yaml）")
	showVersion := flag.Bool("version", false, "显示程序版本和发布状态")
	flag.Parse()
	if *showVersion {
		fmt.Printf("searchExcel %s (%s)\n", buildVersion, releaseStatus)
		return
	}
	if err := app.Run(context.Background(), *configPath, buildVersion, releaseStatus); err != nil {
		log.Fatal(err)
	}
}
