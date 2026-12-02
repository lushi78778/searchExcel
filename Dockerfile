# 第一阶段：编译不依赖 CGO 的 Go 可执行文件。
ARG GO_IMAGE=golang:1.24.5-alpine
ARG RUNTIME_IMAGE=alpine:3.22
FROM ${GO_IMAGE} AS builder

WORKDIR /app

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=$GOPROXY

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 go build -ldflags="-w -s" -o /app/searchExcel .

# 第二阶段：只运行 Go 程序，表格转换不需要 Office 运行时。
FROM ${RUNTIME_IMAGE}

LABEL maintainer="lushi78778"

WORKDIR /app

COPY --from=builder /app/searchExcel .

COPY ./web ./web
COPY ./config.yaml .
COPY ./internal/xlsimport/LICENSE ./licenses/xlsimport/LICENSE
COPY ./internal/xlsimport/LICENSE-APACHE ./licenses/xlsimport/LICENSE-APACHE
COPY ./internal/xlsimport/NOTICE ./licenses/xlsimport/NOTICE
COPY ./internal/xlsimport/stream.go ./internal/xlsimport/workbook.go ./internal/xlsimport/xlsx.go ./internal/xlsimport/textfmt.go ./internal/xlsimport/decrypt.go ./internal/xlsimport/compare.go ./licenses/xlsimport/source/

RUN mkdir -p /app/files
VOLUME /app/files

EXPOSE 8080

ENTRYPOINT ["/app/searchExcel"]
