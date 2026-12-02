.PHONY: run start build clean test race vet fmt check bench package up docker-up docker-down docker-logs tidy

# 本地开发：启动 Web 服务（默认读取 ./config.yaml 或 ./configs/config.yaml）。
run:
	go run ./cmd/server

# 原生启动，不依赖 Docker；源码目录先执行 make build。
start:
	bash scripts/start.sh

build:
	mkdir -p build
	CGO_ENABLED=0 go build -o build/searchExcel ./cmd/server

clean:
	rm -rf build

test:
	go test ./tests/...

race:
	go test -race ./tests/...

vet:
	go vet ./...

fmt:
	gofmt -w cmd internal web tests

check: test vet

# 使用合成工作簿比较存储布局和协程数量，不读取用户数据。
bench:
	go test ./tests -run '^$$' -bench 'BenchmarkIndex(Storage|Pipeline)' -benchmem

package:
	bash scripts/build.sh

up: start

docker-up:
	docker compose up -d --build --wait

docker-down:
	docker compose down

docker-logs:
	docker compose logs -f

tidy:
	go mod tidy
