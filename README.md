# 搜表（searchExcel）

> 当前版本：**v2.6.1**（原生启动 · 自动选择端口 · 内置纯 Go XLS 转换）
>
> 项目仓库：[https://github.com/lushi78778/searchExcel](https://github.com/lushi78778/searchExcel) · [发布说明](docs/RELEASE_NOTES.md) · [XLS 模块说明](docs/xlsimport.md)

**搜表**是一款面向本地办公与归档场景的 **Excel 内容快速检索 Web 工具**。上传包含多层文件夹与内嵌压缩包的 ZIP 后，程序自动递归解压、转换旧版 `.xls` 表格并建立本地 SQLite 倒排索引。输入姓名、编号、身份证号或订单号，即可秒级定位所在文件、完整路径、工作表名、表头与整行内容，并支持下载来源文件与导出 CSV。

所有文件与索引均保存在运行服务的本地设备中，不依赖外部云服务；源码仓库、Docker 镜像与原生程序包均不包含任何用户数据。

---

## 目录

- [核心特性](#核心特性)
- [快速启动](#快速启动)
- [使用指南](#使用指南)
- [支持范围与限制](#支持范围与限制)
- [配置与运行参数](#配置与运行参数)
- [项目目录结构](#项目目录结构)
- [本地开发、测试与打包](#本地开发测试与打包)
- [数据存储、备份与清理](#数据存储备份与清理)
- [常见问题](#常见问题)
- [开源许可与第三方声明](#开源许可与第三方声明)
- [免责声明](#免责声明)

---

## 核心特性

- **零外部 Office 依赖的纯 Go `.xls` 转换**：参考 LibreOffice `sc/source/filter/excel/` 移植实现，无 CGO、无动态库、无需安装 LibreOffice 或 Microsoft Office。支持 BIFF5/7/8 与早期 BIFF 工作簿、默认工作簿保护密码自动解密、多代码页（含 GB18030/Big5/ShiftJIS）、中文内置日期与货币格式，以及常见的 OOXML / Excel 2003 XML (`SpreadsheetML`) / HTML `<table>` 伪装 `.xls`。
- **单二进制内嵌前端资源**：基于 Go 原生 `//go:embed` 将 HTML 模板与静态样式/脚本编译进可执行文件，脱离工作目录限制；同时支持通过 `WEB_DIR` 环境变量覆盖本地前端目录用于开发调试。
- **高并发流式整理管线**：多协程递归解压、多协程 `.xls` 转换、多协程 `excelize` 流式读取，配合单队列批量事务写入 SQLite，避免写锁竞争；表头、整行数据与 `WITHOUT ROWID` 单元格倒排键分离存储，同时向后兼容旧版 `records` 表。
- **批量精确检索与实时进度**：支持一次输入最多 100 个关键词精确匹配整格内容；通过 SSE 推送实时进度，服务运行期间刷新页面可自动恢复任务状态。
- **稳健容错与彻底清理**：坏批次自动隔离至 `files/.failed/`，不阻塞后续重建；优雅停机自动取消任务并回滚未提交事务；“清空全部数据”会删除上传文件并对 `data.db` 执行 `VACUUM` 压缩重建，抹除空闲页历史数据残留并释放磁盘空间。

---

## 快速启动

### 方式一：原生程序包（推荐）

1. 下载与你的系统对应的 ZIP 程序包并解压。
2. **Windows** 双击 `start.bat`，**macOS** 双击 `start.command`，**Linux** 执行 `./start.sh`。
3. 程序自动选择可用端口，在桌面环境打开浏览器。页面打开后直接上传 ZIP 即可。

无需安装 Docker、Go、Office，也无需修改配置文件。`files/` 和 `data.db` 会自动创建在启动目录。端口被占用时会自动换用空闲端口；没有图形界面的环境可访问终端显示的地址。

请使用 ZIP 内的启动脚本，解压后的目录需要可写。源码仓库中的 `scripts/start.*` 同样只启动原生程序；开发者先执行 `make build` 即可使用。

### 方式二：Docker 部署（维护者可选）

普通用户使用上面的原生包即可。已有 Docker 环境的维护者可在源码根目录手动启动：

```bash
mkdir -p files
[ -e data.db ] || touch data.db
docker compose up -d --build --wait
docker compose port search-excel-app 8080  # 查看 Docker 自动分配的主机端口
```

容器采用内嵌前端的 Go 程序和轻量 Alpine 运行环境；终端显示映射端口后，在浏览器访问对应的本机地址。维护命令：

```bash
docker compose ps
docker compose logs -f
docker compose down
```

### 方式三：本地 Go 源码运行

需要 Go **1.24.4 或以上版本**：

```bash
go mod download
make run          # 等价于 go run ./cmd/server
```

---

## 使用指南

### 1. 准备资料

将需要检索的 Excel 文件或目录打包为 **ZIP** 压缩包，支持任意多层子目录与内嵌 ZIP，无需手动逐层解压。程序默认将每个工作表的**第一行作为表头**，其余非空行作为检索数据，读取单元格格式化后的显示值（含带前导零的编号与日期格式）。

### 2. 上传与自动整理

将 ZIP 拖入页面上传区或点击选择文件，系统自动开始解压、转换与建索引，并实时展示阶段、进度与耗时。

- 仅接收 `.zip` 压缩包（不直接接收单个 Excel、RAR 或 7z）。
- 自动识别 `.xlsx` 与 `.xls`（扩展名不区分大小写），自动跳过 `__MACOSX`、`._*` 资源文件、`~$*` Excel 锁文件及其他非表格文件。
- 重复上传同一压缩包会作为独立批次保存，不会覆盖旧资料；后台有任务运行时会阻止并发上传、重建或清空。
- 单个文件无法解析、转换不支持，或被移动、删除、隔离、拒绝访问、占用时，记录该文件路径和系统原因后跳过，继续整理其余文件；完成时显示成功和跳过数量。程序不据此判断文件是否有病毒，也不会执行 Excel 宏。

### 3. 批量搜索与导出

在搜索框中输入完整单元格内容（批量查询时每行一个关键词），点击“搜索资料”或按 `Ctrl + Enter` / `⌘ + Enter`：

- 精确匹配整个单元格，自动去除关键词和单元格首尾空白，区分大小写。
- 支持短姓名与短编号，重复关键词自动去重。
- 单次最多 100 个关键词，每个关键词最多展示 200 条去重命中记录。
- 每条结果展示文件名、完整文件路径、工作表名、表头与整行内容，支持**下载来源文件**与**导出当前结果为 CSV**。

### 4. 资料管理

展开页面底部的“资料管理与处理记录”：

- **重新整理**：扫描 `files/` 下全部有效表格重建索引；单个文件失败时跳过并继续；若没有任何文件成功，或遇到系统错误、任务取消，则保留原有索引。
- **清空全部数据**：删除 `files/` 下所有上传文件及失败批次，清空索引表并执行 `VACUUM` 压缩重建 `data.db`。操作需二次确认且**无法撤销**。

---

## 支持范围与限制

| 项目 | 规则与上限 |
| --- | --- |
| 上传压缩包格式 | 仅支持未加密、未损坏的 ZIP |
| 单个上传体积 | ≤ 512 MB |
| 内嵌 ZIP 层级 | ≤ 8 层 |
| 压缩包条目总数 | 各层合计 ≤ 10,000 项 |
| 递归解压总量 | ≤ 2 GB（含内嵌 ZIP 本身） |
| 支持表格格式 | `.xlsx`、`.xls`（含 BIFF5/7/8、默认保护密码 `.xls`、OOXML/SpreadsheetML/HTML 伪装 `.xls`） |
| 单个 `.xls` 限制 | 文件与 Workbook 流各 ≤ 64 MiB、≤ 256 个工作表、≤ 200 万数据单元格、≤ 50 万共享字符串 |
| 不支持的表格 | 设置了自定义打开密码的加密表格、损坏文件、宏/VBA 执行与公式动态重算 |
| 默认并发协程 | 解压 4（上限 8）、读取索引 4（上限 8）、内置 `.xls` 转换 2（上限 4） |

> **说明**：内置 `.xls` 转换输出的是用于数据检索的**值工作簿**，保留单元格坐标、显示值与数值格式，公式读取文件已有缓存而不重新计算，不恢复公式表达式、合并版式、图表、图片或宏；原 `.xls` 文件始终保留不修改。遇到无法解析或自定义密码加密的文件时，该批次会隔离到 `files/.failed/`，修复或另存为 `.xlsx` 后重新上传即可。

---

## 配置与运行参数

日常使用无需修改任何参数。上传限制、搜索条数和并发数量采用内置默认值，不要求使用者理解或填写。

<details>
<summary>高级设置：仅在维护或迁移数据时使用</summary>

### 可选配置文件

仅为更换数据位置、指定优先端口等特殊情况保留配置兼容。普通程序包及 Docker 镜像不附带配置文件，也无需提供；需要时可手动创建 `config.yaml`，或参考源码中的 [configs/config.yaml](configs/config.yaml)：

```yaml
server:
  port: "8080"
paths:
  files_path: "./files"
database:
  path: "./data.db"
```

配置加载优先级：
1. 命令行参数 `-config /path/to/config.yaml`
2. 环境变量 `CONFIG_PATH`
3. 当前工作目录下的 `./config.yaml`
4. 当前工作目录下的 `./configs/config.yaml`
5. 若均不存在，自动回退上述内置默认值

### 环境变量

| 变量名 | 默认值 | 说明 |
| --- | --- | --- |
| `CONFIG_PATH` | 自动发现 | 指定自定义 YAML 配置文件路径 |
| `WEB_DIR` | 空（使用内嵌资源） | 指定本地 `web/` 目录以覆盖内嵌前端模板与静态资源 |
| `EXTRACT_WORKERS` | `4`（上限 `8`） | ZIP 递归解压协程数 |
| `CONVERT_WORKERS` | `2`（上限 `4`） | 内置 `.xls` 并发转换协程数 |
| `INDEX_WORKERS` | `4`（上限 `8`） | Excel 流式读取协程数 |

降低容器内存占用示例：

```bash
EXTRACT_WORKERS=2 INDEX_WORKERS=2 CONVERT_WORKERS=1 docker compose up -d --wait
```

无需为端口占用修改配置。原生程序会自动选空闲端口，桌面环境打开对应地址；Docker 部署由 Docker 自动分配主机端口。在无图形界面或远程环境中，请访问终端显示的地址；Docker 也可通过 `docker compose port search-excel-app 8080` 查询。

### 镜像与代理源切换

`docker-compose.yml` 默认配置了 DaoCloud 镜像加速与 Go 国内代理，可按需切回官方源构建：

```bash
GO_IMAGE=golang:1.24.5-alpine RUNTIME_IMAGE=alpine:3.22 \
GOPROXY=https://proxy.golang.org,direct \
docker compose up -d --build --wait
```

</details>

### 主要 HTTP 接口

| 方法与路径 | 说明 |
| --- | --- |
| `GET /` | Web 单页应用首页 |
| `GET /api/system/status` | 获取运行状态、任务快照、已索引文件/键统计与目录可写性 |
| `GET /api/system/progress` | SSE 实时进度事件流 |
| `POST /api/upload/zip` | 上传 ZIP 压缩包并触发后台解压、转换与索引 |
| `POST /api/search` | 批量精确搜索接口（JSON `{ "query": "关键词1\n关键词2" }`） |
| `GET /api/download?path=...` | 下载已上传的来源文件（校验路径防穿越） |
| `POST /api/system/rebuild` | 重新扫描 `files/` 重建索引 |
| `POST /api/system/clear` | 清空上传文件与索引并压缩重建 `data.db` |

---

## 项目目录结构

项目采用现代 Go Web 分层架构，将 **可执行入口与业务源码（`cmd/`、`internal/`）**、**测试代码与样本（`tests/`）**、**前端/配置/脚本/许可资源（`web/`、`configs/`、`scripts/`、`third_party/`、`docs/`）** 清晰分离：

```text
searchExcel/
├── cmd/                            # 可执行程序入口
│   ├── server/
│   │   └── main.go                 # Web 服务主入口（支持 -config）
│   └── xlsverify/
│       └── main.go                 # 开发期 XLS 转换结果对照校验 CLI
├── internal/                       # 纯生产业务与底层代码（无测试与杂项资源）
│   ├── app/
│   │   └── server.go               # 依赖装配、HTTP 服务生命周期与优雅停机
│   ├── config/
│   │   └── config.go               # 配置定义、默认值与多级路径自动发现
│   ├── handler/                    # HTTP 传输层
│   │   ├── dto.go                  # 接口请求与响应数据结构
│   │   ├── router.go               # Gin 路由注册与内嵌/外部前端资源挂载
│   │   ├── search.go               # 批量精确搜索接口
│   │   ├── system.go               # 状态检查、SSE 进度、下载、重建与清空接口
│   │   └── upload.go               # ZIP 上传接收与体积校验接口
│   ├── service/                    # 领域服务层
│   │   ├── archive.go              # ZIP 安全校验、预算限制与并发递归解压
│   │   ├── convert.go              # 旧版 .xls 并发转换调度与 .converted 标记管理
│   │   ├── file.go                 # 上传任务编排、并发任务组与失败批次隔离
│   │   ├── indexer.go              # 多协程 Excel 流式读取与单事务调度
│   │   ├── pipeline.go             # SQLite 表结构定义与批量事务写入器
│   │   └── searcher.go             # 精确检索、旧表兼容与 VACUUM 压缩清理
│   ├── sse/
│   │   └── broker.go               # SSE 实时广播与任务快照状态机
│   └── xlsimport/                  # 纯 Go XLS 解析与值工作簿转换引擎（MPL-2.0）
│       ├── compare.go              # 转换结果与参考 XLSX 的逐格比对工具库
│       ├── decrypt.go              # 默认工作簿保护密码验签与 RC4 分块解密
│       ├── stream.go               # BIFF 记录流拆分、CONTINUE 续段与多代码页解码
│       ├── textfmt.go              # OOXML / SpreadsheetML / HTML 表格兼容导入
│       ├── workbook.go             # OLE 容器探测与 BIFF2-8 工作簿/工作表状态机
│       └── xlsx.go                 # 内置地区数值格式映射与无路径限制 XLSX 写出
├── tests/                          # 独立测试代码层（单元测试、集成测试、Fuzz 与基准）
│   ├── benchmark_test.go           # 存储布局与多协程索引管线基准测试
│   ├── service_test.go             # 解压、转换、索引、清理与 Web 路由集成测试
│   ├── sse_test.go                 # SSE 并发广播与重连快照测试
│   ├── xlsimport_test.go           # BIFF 解析、解密、多格式与模糊测试
│   └── testdata/
│       └── xls/                    # 合成测试样本（不含任何用户数据）
│           ├── cached.b64
│           ├── compat.b64
│           └── expected.json
├── web/                            # Web 前端静态与模板资源
│   ├── embed.go                    # go:embed 内嵌声明
│   ├── static/
│   │   ├── css/style.css           # 页面样式
│   │   └── js/main.js              # 上传、SSE 进度、批量检索与导出交互逻辑
│   └── templates/
│       └── index.html              # 主页面模板
├── configs/
│   └── config.yaml                 # 可选高级配置示例
├── scripts/                        # 运维、启动与多平台打包脚本
│   ├── build.sh                    # Windows/macOS/Linux amd64/arm64 交叉编译打包
│   ├── start.bat                   # Windows 原生程序启动脚本
│   ├── start.command               # macOS 原生程序启动脚本
│   └── start.sh                    # Linux/macOS 原生程序启动脚本
├── third_party/
│   └── xlsimport/                  # 移植模块开源许可证与来源声明
│       ├── LICENSE                 # MPL-2.0 正文
│       ├── LICENSE-APACHE          # Apache-2.0 历史声明正文
│       └── NOTICE                  # 固定参考 commit 与许可说明
├── docs/                           # 项目文档
│   ├── RELEASE_NOTES.md            # 版本发布说明
│   └── xlsimport.md                # XLS 移植模块边界与对照验证文档
├── Dockerfile                      # 多阶段极简镜像构建
├── docker-compose.yml              # 容器编排与卷挂载配置
├── Makefile                        # 统一开发、测试、基准与打包入口
├── go.mod                          # Go 模块依赖声明
├── go.sum                          # 依赖校验和
└── README.md                       # 项目主说明文档
```

---

## 本地开发、测试与打包

### 常用开发命令

```bash
make run           # 启动本地 Web 服务（go run ./cmd/server）
make build         # 编译无 CGO 单二进制至 build/searchExcel
make start         # 运行已构建的原生程序并自动打开页面
make clean         # 清理 build/ 编译产物
make test          # 运行全部单元测试与集成测试（go test ./tests/...）
make vet           # 静态代码检查（go vet ./...）
make check         # 执行 test + vet
make race          # 竞态检测（go test -race ./tests/...）
make bench         # 运行合成工作簿存储与并发管线基准测试
make fmt           # 统一格式化 cmd/ internal/ web/ tests/
```

### XLS 转换对照验证（开发用）

维护者的持续集成与自动发布规则见 [构建与发布说明](https://github.com/lushi78778/searchExcel/blob/master/.github/CI_RELEASE.md)。仅主/次版本升级自动发布，补丁版本不自动发布。

可使用独立的 `cmd/xlsverify` CLI 将内置 Go 转换结果与 LibreOffice/Excel 生成的参考 `.xlsx` 逐表逐格比对（仅输出差异位置 JSON，不泄露单元格内容）：

```bash
go run ./cmd/xlsverify -xls /path/to/source.xls -reference /path/to/reference.xlsx
```

### 多平台原生程序包构建

```bash
./scripts/build.sh                # 打包全部 6 个目标平台至 build/
./scripts/build.sh darwin/arm64   # 仅打包指定平台
```

支持 `windows`、`darwin`、`linux` 的 `amd64` 与 `arm64`。每个发布包包含内嵌前端资源的单文件可执行程序、文档、启动脚本以及 `licenses/xlsimport/`（许可证正文与受 MPL-2.0 约束文件的 Go 源码）。

---

## 数据存储、备份与清理

运行时产生的数据文件均已被 `.gitignore` 与 `.dockerignore` 排除：

| 路径 | 用途 |
| --- | --- |
| `files/` | 解压后的原始 Excel、转换生成的检索工作簿及 `.converted` 标记 |
| `files/.failed/` | 转换或读取失败的隔离批次 |
| `data.db` | SQLite 搜索索引数据库 |
| `data.db-*` | SQLite 运行日志（整理期间请勿手动删除） |
| `build/` | 本地编译与打包产物 |

- **日常清空**：推荐使用页面中的“清空全部数据”按钮，自动删除 `files/` 并原地 `VACUUM` 收缩 `data.db`。
- **备份与迁移**：先在程序窗口按 `Ctrl+C` 正常停止服务，再复制 `files/` 与 `data.db`；使用 Docker 部署时通过 `docker compose down` 停止。
- **完全恢复为全新状态**（操作不可撤销，请先备份）：

```bash
# 先在程序窗口按 Ctrl+C 停止服务，再执行以下命令。
rm -rf files
rm -f data.db data.db-journal data.db-wal data.db-shm
./scripts/start.sh
```

---

## 常见问题

- **上传目录不可写**：请检查本机 `files/` 权限，或确认 Docker Desktop 的 File Sharing 已允许共享项目目录；页面顶部会自动提示权限检查结果。
- **搜索无结果**：请确认整理任务已显示“处理完成”、关键词与目标单元格完整内容一致（区分大小写），以及目标内容并非位于第一行表头。
- **同一内容出现两次**：先比较完整文件路径中的“导入-…”批次目录。不同批次会分别保留，文件名相同不代表同一来源；同一实际文件的绝对路径、相对路径或符号链接别名会统一去重。程序窗口会记录接收时间、批次名称、上传大小及处理结果，排查时可据此核对，不记录单元格内容。
- **部分 `.xls` 转换失败**：请在“资料管理与处理记录”中查看具体原因。若文件设置了自定义打开密码或已损坏，请在 Excel 中打开另存为 `.xlsx` 后重新压缩上传。
- **文件被安全软件处理**：查看“资料管理与处理记录”里的跳过路径和原因。文件不存在、访问被拒绝或占用时，其余正常文件继续整理；是否存在安全风险，请根据安全软件记录核实。
- **Windows 启动脚本报错或乱码**：完整解压 Windows 程序包，运行其中的 `start.bat`。新启动器使用 ASCII 命令及 CRLF 换行，中文状态由程序输出；支持路径中的中文、空格及括号。
- **Docker 启动提示 `data.db` 异常**：若首次手动运行 `docker compose up` 前未先创建空文件 `data.db`，Docker 会将其误建为目录。请先停止容器、确认目录内无重要数据后删除该目录，再执行 `touch data.db` 或按上面的 Docker 手动步骤启动。

---

## 开源许可与第三方声明

- `internal/xlsimport/` 移植参考 LibreOffice XLS 导入模块，该目录源码采用 **MPL-2.0** 许可并保留原始 Apache-2.0 历史声明。完整许可正文与固定参考来源见 [third_party/xlsimport/NOTICE](third_party/xlsimport/NOTICE)、[LICENSE](third_party/xlsimport/LICENSE) 及 [LICENSE-APACHE](third_party/xlsimport/LICENSE-APACHE)。
- Docker 镜像与原生发布包均随附上述许可文件及受 MPL-2.0 约束的 Go 源码副本。
- 第三方 Go 依赖（Gin、Excelize、mscfb、modernc.org/sqlite 等）遵循各自原有开源许可。

---

## 免责声明

> **本软件及其构建产物、发布包均按“现状（AS IS）”和“可用状态（AS AVAILABLE）”提供，不附带任何明示或暗示的担保，不承诺搜索结果完整、准确、无遗漏、持续可用或适用于特定业务目的。使用前请务必备份原始资料，并自行核验所有检索结果。**

1. **合法授权使用**：请仅导入、检索和导出您已获得合法授权的数据与文件。涉及个人信息、敏感数据或第三方资料的收集、存储、处理与分发，由使用者自行负责取得必要授权并遵守适用法律法规与合规要求，严禁用于未授权的数据获取、泄露或其他违法用途。
2. **检索结果需人工核验**：由于表格格式差异、公式缓存陈旧、合并单元格、空白行、文件损坏、加密或转换边界等因素，搜索结果可能存在遗漏或显示偏差。检索结果仅用于辅助定位，请始终以原始来源 Excel 文件为准，**不应作为重要业务、财务、法务或行政决策的唯一依据**。
3. **数据安全与备份责任**：上传、解压、转换、索引、重建、清空、版本升级、进程异常中断或存储介质故障等情况均可能导致数据丢失、损坏或误删。请定期做好离线备份；页面中的“清空全部数据”及手动清理操作均无法通过本工具撤销。
4. **访问控制与部署安全**：本工具定位为本地检索工具，**不内置账号登录、身份认证、权限隔离或传输加密功能**。如需在局域网、服务器或公网环境部署，使用者须自行配置反向代理、HTTPS、身份认证、防火墙限制与备份策略，切勿将包含敏感资料的服务直接暴露给不受信任的网络或访问者。
5. **兼容性与验证边界**：不保证所有操作系统、硬件架构、ZIP 变体、Excel 历史版本或第三方组件均完全兼容。项目中的测试与验证仅覆盖既有测试用例与环境，不构成对全部生产环境或未知文件样本的适用性保证。
6. **责任限制**：在适用法律允许的最大范围内，作者及贡献者不对因使用、无法使用或依赖本软件所导致的任何直接、间接、附带、特殊或后果性损失（包括但不限于数据丢失、业务中断、利润损失或合规风险）承担责任；本声明不排除适用法律强制规定不可排除或限制的责任。
