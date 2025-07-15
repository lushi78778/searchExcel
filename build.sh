#!/bin/bash
# =================================================================
# Go 跨平台批次編譯腳本
# =================================================================

# 你的應用程式名稱
APP_NAME="searchExcel"

# 要編譯的目標平台列表
TARGETS=(
    # Windows
    "windows/amd64"    # 64位元 Windows (最常見)
    "windows/arm64"    # ARM架構的 Windows

    # macOS (Darwin)
    "darwin/amd64"     # Intel 晶片的 Mac
    "darwin/arm64"     # Apple Silicon 晶片 (M1/M2/M3...) 的 Mac

    # Linux
    "linux/amd64"      # 64位元 Linux (最常見的伺服器和桌面系統)
    "linux/arm64"      # 64位元 ARM Linux (如 樹莓派4/5, 部分雲端伺服器)

    # FreeBSD (常見於伺服器)
    "freebsd/amd64"    # 64位元 FreeBSD
)

# 建立存放編譯結果的資料夾
rm -rf ./build
mkdir ./build

echo "======= 開始進行主流平台批次編譯 ======="

# 迴圈遍歷所有目標平台
for target in "${TARGETS[@]}"; do
    GOOS=$(echo $target | cut -f1 -d'/')
    GOARCH=$(echo $target | cut -f2 -d'/')

    OUTPUT_NAME="./build/${APP_NAME}_${GOOS}_${GOARCH}"

    if [ "$GOOS" = "windows" ]; then
        OUTPUT_NAME+=".exe"
    fi

    echo "正在編譯 -> ${OUTPUT_NAME}"

    env GOOS=$GOOS GOARCH=$GOARCH go build -o $OUTPUT_NAME .

    if [ $? -ne 0 ]; then
        echo "錯誤：編譯 ${target} 失敗！"
    fi
done

echo "======= 全部編譯完成！======="
echo "所有執行檔都已儲存在 ./build 資料夾中。"