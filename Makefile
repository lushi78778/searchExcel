# Makefile

.PHONY: run build tidy

# 執行應用程式 (開發模式)
run:
	@go run main.go

# 編譯應用程式
build:
	@go build -o excel-search main.go

# 整理 go.mod 檔案
tidy:
	@go mod tidy