#!/usr/bin/env bash
# 为指定平台交叉编译并打包（前端静态资源已通过 go:embed 内嵌至可执行文件）。
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in go zip python3; do
    if ! command -v "$tool" >/dev/null 2>&1; then
        echo "缺少命令：$tool，请安装后重试。" >&2
        exit 1
    fi
done

APP_NAME="searchExcel"
PACKAGE_VERSION="${SEARCH_EXCEL_VERSION:-dev}"
PACKAGE_STATUS="${SEARCH_EXCEL_STATUS:-development}"
python3 -B scripts/build_info.py "$PACKAGE_VERSION" "$PACKAGE_STATUS"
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

rm -rf ./build
mkdir -p ./build
failed=0
for target in "${TARGETS[@]}"; do
    target_os="${target%/*}"
    target_arch="${target#*/}"
    package_name="${APP_NAME}_${target_os}_${target_arch}"
    archive_name="$package_name"
    if [ "$PACKAGE_VERSION" != dev ]; then
        archive_name="${APP_NAME}_${PACKAGE_VERSION}_${PACKAGE_STATUS}_${target_os}_${target_arch}"
    fi
    output_dir="./build/${package_name}"
    binary_name="$APP_NAME"
    [ "$target_os" != windows ] || binary_name="${APP_NAME}.exe"
    mkdir -p "$output_dir"
    echo "正在编译：$target"
    if ! env CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" go build -trimpath \
        -ldflags="-w -s -X main.buildVersion=$PACKAGE_VERSION -X main.releaseStatus=$PACKAGE_STATUS" \
        -o "$output_dir/$binary_name" ./src/cmd/server; then
        echo "编译失败：$target" >&2
        rm -rf "$output_dir"
        failed=$((failed + 1))
        continue
    fi
    mkdir -p "$output_dir/docs"
    # 保留文档层级，并将源码仓库路径改为程序包中实际存在的位置。
    sed -e 's|](configs/config.example.yaml)|](https://github.com/lushi78778/searchExcel/blob/master/configs/config.example.yaml)|g' \
        -e 's|](docker-compose.yml)|](https://github.com/lushi78778/searchExcel/blob/master/docker-compose.yml)|g' \
        -e 's|third_party/xlsimport/|licenses/xlsimport/|g' \
        README.md > "$output_dir/README.md"
    for document in docs/*.md; do
        sed 's|third_party/xlsimport/|licenses/xlsimport/|g' "$document" > "$output_dir/docs/$(basename "$document")"
    done
    # 随包提供移植模块许可和受 MPL 约束文件的可读 Go 源码。
    license_dir="$output_dir/licenses/xlsimport"
    mkdir -p "$license_dir/source"
    cp third_party/xlsimport/LICENSE third_party/xlsimport/LICENSE-APACHE third_party/xlsimport/NOTICE "$license_dir/"
    for source in src/xlsimport/*.go; do
        case "$source" in *_test.go) continue ;; esac
        cp "$source" "$license_dir/source/"
    done
    go run ./scripts/licensebundle -binary "$output_dir/$binary_name" -output "$output_dir/licenses"
    python3 -B scripts/build_info.py "$PACKAGE_VERSION" "$PACKAGE_STATUS" --target "$target" \
        --binary "$output_dir/$binary_name" --output "$output_dir/BUILD_INFO.json"
    if [ "$target_os" = windows ]; then
        # 与源码启动器共用 ASCII 内容；显式生成 CRLF，避免 cmd 错误拆分 UTF-8 行。
        awk '{ sub(/\r$/, ""); printf "%s\r\n", $0 }' scripts/start.bat > "$output_dir/start.bat"
    else
        launcher="start.sh"
        [ "$target_os" != darwin ] || launcher="start.command"
        cat > "$output_dir/$launcher" <<'SH'
#!/usr/bin/env bash
# 原生程序包直接运行，不需要 Docker。
set -euo pipefail
cd "$(dirname "$0")"
echo '正在启动搜表，使用期间请保留此窗口。'
exec ./searchExcel
SH
        chmod +x "$output_dir/$launcher"
    fi
    (cd build && zip -qr "${archive_name}.zip" "$package_name")
    rm -rf "$output_dir"
    echo "打包完成：build/${archive_name}.zip"
done

if [ "$failed" -gt 0 ]; then
    echo "$failed 个平台编译失败，请查看上方错误。" >&2
    exit 1
fi
echo '全部打包完成，压缩包中不包含任何录入数据。'
