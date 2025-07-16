#!/bin/bash
# =================================================================
# Go 跨平台批次編譯與打包腳本 (v3 - 含一鍵啟動器)
#
# 這個腳本會為每個目標平台建立一個完整的應用程式包，
# 其中包含：
#   1. 編譯好的執行檔
#   2. 前端資源 (web 資料夾)
#   3. 設定檔 (config.yaml)
#   4. 一個可直接雙擊的「啟動腳本」
# 最後將所有內容壓縮為一個 ZIP 檔案。
# =================================================================

# --- 設定區 ---
# 應用程式名稱
APP_NAME="searchExcel"
# 預設的服務位址 (用於在瀏覽器中開啟)
APP_URL="http://127.0.0.1:8080"
# ----------------

# 要編譯的目標平台列表
TARGETS=(
    "windows/amd64"
    "windows/arm64"
    "darwin/amd64"
    "darwin/arm64"
    "linux/amd64"
    "linux/arm64"
)

# 清理並建立存放所有編譯結果的根資料夾
rm -rf ./build
mkdir ./build

echo "======= 開始進行主流平台批次編譯與打包 ======="

# 迴圈遍歷所有目標平台
for target in "${TARGETS[@]}"; do
    GOOS=$(echo $target | cut -f1 -d'/')
    GOARCH=$(echo $target | cut -f2 -d'/')

    OUTPUT_DIR_NAME="${APP_NAME}_${GOOS}_${GOARCH}"
    OUTPUT_DIR="./build/${OUTPUT_DIR_NAME}"
    mkdir -p "$OUTPUT_DIR"

    OUTPUT_BINARY="${OUTPUT_DIR}/${APP_NAME}"
    if [ "$GOOS" = "windows" ]; then
        OUTPUT_BINARY+=".exe"
    fi

    echo "-----------------------------------"
    echo "正在處理 -> ${target}"

    # 步驟 1: 編譯應用程式
    echo "  [1/5] 編譯執行檔..."
    env GOOS=$GOOS GOARCH=$GOARCH go build -o "$OUTPUT_BINARY" .
    if [ $? -ne 0 ]; then
        echo "  錯誤：編譯 ${target} 失敗！跳過此平台。"
        rm -rf "$OUTPUT_DIR"
        continue
    fi

    # 步驟 2: 複製 web 資料夾和設定檔
    echo "  [2/5] 複製資源檔案..."
    cp -r ./web "$OUTPUT_DIR/"
    cp ./config.yaml "$OUTPUT_DIR/"

    # 【核心變更】步驟 3: 建立平台專屬的啟動腳本
    echo "  [3/5] 建立一鍵啟動腳本..."
    if [ "$GOOS" = "windows" ]; then
        # 為 Windows 建立 .bat 批次檔
        LAUNCHER_NAME="start.bat"
        echo "@echo off" > "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "chcp 65001 > nul" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "echo 正在啟動 searchExcel 服務..." >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "echo 請勿關閉此視窗。" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "cd /d \"%~dp0\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "start \"\" \"${APP_NAME}.exe\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "echo 等待服務啟動 (3秒)..." >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "timeout /t 3 /nobreak > nul" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "echo 正在打開瀏覽器..." >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "start ${APP_URL}" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
    else
        # 為 macOS 和 Linux 建立 .sh (或 .command) 腳本
        LAUNCHER_NAME="start.sh"
        if [ "$GOOS" = "darwin" ]; then
            LAUNCHER_NAME="start.command"
        fi
        echo "#!/bin/bash" > "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "# 自動切換到腳本所在的目錄" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "cd \"\$(dirname \"\$0\")\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "echo \"正在啟動 searchExcel 服務...\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "echo \"服務運行期間，請勿關閉此終端機視窗。\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "./${APP_NAME} &" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "echo \"等待服務啟動 (3秒)...\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "sleep 3" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        echo "echo \"正在打開瀏覽器...\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        if [ "$GOOS" = "darwin" ]; then
            echo "open \"${APP_URL}\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        else
            echo "xdg-open \"${APP_URL}\"" >> "${OUTPUT_DIR}/${LAUNCHER_NAME}"
        fi
        # 賦予腳本執行權限
        chmod +x "${OUTPUT_DIR}/${LAUNCHER_NAME}"
    fi

    # 步驟 4: 壓縮打包
    echo "  [4/5] 正在壓縮為 ZIP 檔案..."
    (cd ./build && zip -r "${OUTPUT_DIR_NAME}.zip" "${OUTPUT_DIR_NAME}" > /dev/null 2>&1)
    if [ $? -ne 0 ]; then
        echo "  錯誤：壓縮 ${OUTPUT_DIR} 失敗！"
    else
        # 步驟 5: 清理原始資料夾
        rm -rf "$OUTPUT_DIR"
        echo "  完成 -> ./build/${OUTPUT_DIR_NAME}.zip"
    fi
done

echo "==================================="
echo "全部編譯與打包完成！"
echo "所有應用程式包都已儲存在 ./build 資料夾中。"
