# 第一阶段：编译内嵌前端资源、不依赖 CGO 的 Go 可执行文件。
ARG GO_IMAGE=golang:1.24.5-alpine
ARG RUNTIME_IMAGE=alpine:3.22
FROM ${GO_IMAGE} AS builder

WORKDIR /app

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=$GOPROXY

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 go build -ldflags="-w -s" -o /app/searchExcel ./cmd/server

# 第二阶段：极简运行镜像，前端资源已内嵌，表格转换无需 Office 运行时。
FROM ${RUNTIME_IMAGE}

LABEL maintainer="lushi78778"

WORKDIR /app

COPY --from=builder /app/searchExcel .
COPY ./third_party/xlsimport/LICENSE ./third_party/xlsimport/LICENSE-APACHE ./third_party/xlsimport/NOTICE ./licenses/xlsimport/
COPY ./internal/xlsimport/*.go ./licenses/xlsimport/source/

RUN mkdir -p /app/files
VOLUME /app/files

EXPOSE 8080

ENTRYPOINT ["/app/searchExcel"]
