#!/usr/bin/env bash
# 为指定平台编译并打包，只收录程序、前端资源、配置和使用说明。
set -euo pipefail
cd "$(dirname "$0")"

for tool in go zip; do
    if ! command -v "$tool" >/dev/null 2>&1; then
        echo "缺少命令：$tool，请安装后重试。" >&2
        exit 1
    fi
done

APP_NAME="searchExcel"
TARGETS=(windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 linux/amd64 linux/arm64)
if [ "$#" -gt 0 ]; then
    TARGETS=("$@")
fi
for target in "${TARGETS[@]}"; do
    case "$target" in
        windows/amd64|windows/arm64|darwin/amd64|darwin/arm64|linux/amd64|linux/arm64) ;;
        *) echo "不支持的平台：$target，请使用 windows、darwin 或 linux 的 amd64、arm64 组合。" >&2; exit 1 ;;
    esac
done

# 构建目录只存放可再生的编译产物。
rm -rf ./build
mkdir -p ./build
failed=0
for target in "${TARGETS[@]}"; do
    target_os="${target%/*}"
    target_arch="${target#*/}"
    package_name="${APP_NAME}_${target_os}_${target_arch}"
    output_dir="./build/${package_name}"
    binary_name="$APP_NAME"
    [ "$target_os" != windows ] || binary_name="${APP_NAME}.exe"
    mkdir -p "$output_dir"
    echo "正在编译：$target"
    if ! env CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" go build -trimpath -ldflags="-w -s" -o "$output_dir/$binary_name" .; then
        echo "编译失败：$target" >&2
        rm -rf "$output_dir"
        failed=$((failed + 1))
        continue
    fi
    cp -R web "$output_dir/"
    cp config.yaml README.md RELEASE_NOTES.md "$output_dir/"
    # 随包提供移植模块许可和受 MPL 约束文件的可读 Go 源码。
    license_dir="$output_dir/licenses/xlsimport"
    mkdir -p "$license_dir/source"
    cp internal/xlsimport/LICENSE internal/xlsimport/LICENSE-APACHE internal/xlsimport/NOTICE "$license_dir/"
    for source in internal/xlsimport/*.go; do
        case "$source" in *_test.go) continue ;; esac
        cp "$source" "$license_dir/source/"
    done
    if [ "$target_os" = windows ]; then
        cat > "$output_dir/start.bat" <<'BAT'
@echo off
chcp 65001 >nul
cd /d "%~dp0"
echo 正在启动搜表，请保留程序窗口。
start "搜表服务" "searchExcel.exe"
timeout /t 2 /nobreak >nul
start "" "http://127.0.0.1:8080"
BAT
    else
        launcher="start.sh"
        [ "$target_os" != darwin ] || launcher="start.command"
        cat > "$output_dir/$launcher" <<'SH'
#!/usr/bin/env bash
# 原生程序包直接运行，不需要 Docker。
set -euo pipefail
cd "$(dirname "$0")"
echo '正在启动搜表，使用期间请保留此窗口。'
./searchExcel &
server_pid=$!
trap 'kill "$server_pid" 2>/dev/null || true' EXIT INT TERM
(
    sleep 2
    case "$(uname -s)" in
        Darwin) open 'http://127.0.0.1:8080' || true ;;
        Linux) if command -v xdg-open >/dev/null 2>&1; then xdg-open 'http://127.0.0.1:8080' >/dev/null 2>&1 || true; fi ;;
    esac
) &
wait "$server_pid"
SH
        chmod +x "$output_dir/$launcher"
    fi
    (cd build && zip -qr "${package_name}.zip" "$package_name")
    rm -rf "$output_dir"
    echo "打包完成：build/${package_name}.zip"
done

if [ "$failed" -gt 0 ]; then
    echo "$failed 个平台编译失败，请查看上方错误。" >&2
    exit 1
fi
echo '全部打包完成，压缩包中不包含任何录入数据。'
