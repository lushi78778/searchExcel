.PHONY: run start build clean test test-go test-web test-release race vet fmt check bench package up docker-up docker-down docker-logs tidy

# 本地源码启动；无配置文件时使用内置默认值。
run:
	go run ./src/cmd/server

# 原生启动，不依赖 Docker；源码目录先执行 make build。
start:
	bash scripts/start.sh

build:
	mkdir -p build
	CGO_ENABLED=0 go build -o build/searchExcel ./src/cmd/server

# 仅清理编译产物；不删除上传文件或数据库。
clean:
	rm -rf build

test: test-go test-web test-release

test-go:
	go test ./...

test-web:
	node --test test/frontend/*.test.cjs

test-release:
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s test/release -p 'test_*.py'

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w src resources test

check: test vet

# 使用合成工作簿比较存储布局和协程数量，不读取用户数据。
bench:
	go test ./test/unit/service -run '^$$' -bench 'BenchmarkIndex(Storage|Pipeline)' -benchmem

package:
	bash scripts/build.sh

up: start

docker-up:
	@test ! -e data.db || test -s database/data.db || { printf '%s\n' '检测到旧版 data.db，请先按 docs/DEPLOYMENT.md 停止旧容器并迁入 database/。'; exit 1; }
	mkdir -p files database
	docker compose up -d --build --wait

docker-down:
	docker compose down

docker-logs:
	docker compose logs -f

tidy:
	go mod tidy
