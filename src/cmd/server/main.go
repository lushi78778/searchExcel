package main

import (
	"context"
	"flag"

	"github.com/lushi78778/searchExcel/src/app"
)

func main() {
	configPath := flag.String("config", "", "配置文件路径（默认依次查找 ./config.yaml 与 ./configs/config.yaml）")
	flag.Parse()
	app.Run(context.Background(), *configPath)
}
