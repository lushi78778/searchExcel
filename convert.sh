#!/bin/bash
# =================================================================
# 使用 LibreOffice 將資料夾內所有 .xls 檔案【就地】轉換為 .xlsx
# 新的 .xlsx 檔案會儲存在與原始 .xls 相同的資料夾中 此文件保留用，目前项目中无用
# =================================================================

# --- 設定區 ---
# 來源資料夾：包含所有需要轉換的 .xls 檔案的根目錄
SOURCE_DIR="./files"
# --------------

# LibreOffice 的執行檔路徑 (macOS 上的標準路徑)
SOFFICE="/Applications/LibreOffice.app/Contents/MacOS/soffice"

# 檢查 LibreOffice 是否安裝在預設位置
if [ ! -f "$SOFFICE" ]; then
    echo "錯誤：找不到 LibreOffice。請確認您已安裝 LibreOffice，並且路徑是 '$SOFFICE'。"
    exit 1
fi

echo "======= 開始就地轉換檔案 ======="
echo "將會掃描 '$SOURCE_DIR' 及其所有子資料夾..."
echo "這可能需要幾分鐘時間，請稍候..."

# 遞迴尋找所有 .xls 檔案並進行轉換
find "$SOURCE_DIR" -type f -name "*.xls" | while read file; do
    # 獲取檔案所在的目錄路徑
    output_dir=$(dirname "$file")

    echo "正在轉換: $file"

    # 使用 --outdir 將轉換後的檔案輸出到原始目錄
    "$SOFFICE" --headless --convert-to xlsx --outdir "$output_dir" "$file"
done

echo "======= 全部轉換完成！======="
echo "所有新的 .xlsx 檔案都已儲存在其原始資料夾中。"