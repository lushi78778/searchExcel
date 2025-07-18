# Dockerfile (v4.0 - 使用專用的 LibreOffice 映像檔)

# --- 階段 1: 編譯 Go 應用程式 ---
FROM golang:1.24.5-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# 編譯應用程式為一個靜態連結的執行檔
RUN CGO_ENABLED=0 go build -ldflags="-w -s" -o /app/searchExcel .


# --- 階段 2: 建立最終的運行環境 ---
FROM linuxserver/libreoffice:latest

# 作者標籤
LABEL maintainer="lushi78778"

# 設定工作目錄
WORKDIR /app

# 從 builder 階段複製我們編譯好的應用程式
COPY --from=builder /app/searchExcel .

# 複製前端資源和設定檔
COPY ./web ./web
COPY ./config.yaml .

# 建立用於存放上傳檔案和資料庫的資料夾
# 使用 VOLUME 來確保這些資料在容器重啟後依然存在
RUN mkdir -p /app/files
VOLUME /app/files

# 暴露埠號
EXPOSE 8080

# 容器啟動時執行的命令
# 覆寫基礎映像檔的預設命令，改為啟動我們的 searchExcel 服務
CMD ["./searchExcel"]
