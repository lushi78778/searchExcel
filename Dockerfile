# 第一阶段：编译不依赖 CGO 的 Go 可执行文件。
FROM golang:1.24.5-alpine AS builder

WORKDIR /app

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=$GOPROXY

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 go build -ldflags="-w -s" -o /app/searchExcel .

# 第二阶段：提供无图形界面的表格转换环境。
FROM alpine:3.22

ARG ALPINE_MIRROR=https://dl-cdn.alpinelinux.org/alpine
RUN sed -i "s|https://dl-cdn.alpinelinux.org/alpine|${ALPINE_MIRROR}|g" /etc/apk/repositories \
    && apk add --no-cache libreoffice-calc font-noto-cjk

# Calc 初始化依赖 Writer 的共享注册组件，构建时验证可用性。
RUN apk add --no-cache libreoffice-writer \
    && soffice --headless --version

LABEL maintainer="lushi78778"

WORKDIR /app

COPY --from=builder /app/searchExcel .

COPY ./web ./web
COPY ./config.yaml .

RUN mkdir -p /app/files
VOLUME /app/files

EXPOSE 8080

ENTRYPOINT ["/app/searchExcel"]
