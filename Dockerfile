# 第一阶段：编译内嵌前端资源、不依赖 CGO 的 Go 可执行文件。
ARG GO_IMAGE=golang:1.26.11-alpine
ARG RUNTIME_IMAGE=alpine:3.22
FROM ${GO_IMAGE} AS builder

WORKDIR /app

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=$GOPROXY

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 go build -ldflags="-w -s" -o /app/searchExcel ./src/cmd/server
RUN go run ./scripts/licensebundle -binary /app/searchExcel -output /app/licenses

# 第二阶段只打包原生程序、第三方许可清单与 XLS 模块源码。
FROM ${RUNTIME_IMAGE}

LABEL maintainer="lushi78778"

WORKDIR /app

COPY --from=builder /app/searchExcel .
COPY --from=builder /app/licenses ./licenses
COPY ./third_party/xlsimport/LICENSE ./third_party/xlsimport/LICENSE-APACHE ./third_party/xlsimport/NOTICE ./licenses/xlsimport/
COPY ./src/xlsimport/*.go ./licenses/xlsimport/source/

RUN mkdir -p /app/files
VOLUME /app/files

EXPOSE 8080

ENTRYPOINT ["/app/searchExcel"]
