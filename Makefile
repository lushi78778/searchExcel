.PHONY: run build test race vet fmt check bench package up down logs tidy

# 本地开发：从项目根目录启动，使用当前配置。
run:
	go run .

build:
	mkdir -p build
	CGO_ENABLED=0 go build -o build/searchExcel .

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w main.go api internal cmd

check: test vet

# 使用合成工作簿比较存储布局和协程数量，不读取用户数据。
bench:
	go test ./internal/service -run '^$$' -bench 'BenchmarkIndex(Storage|Pipeline)' -benchmem

package:
	bash build.sh

up:
	bash start.sh

down:
	docker compose down

logs:
	docker compose logs -f

tidy:
	go mod tidy
