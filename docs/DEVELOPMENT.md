# 开发指南

[返回项目说明](../README.md) · [部署](DEPLOYMENT.md) · [构建与发布](RELEASING.md)

## 环境与入口

服务和 XLS 模块使用纯 Go。构建版本以 `go.mod` 为准，当前为 Go 1.26.11。前端测试需要 Node.js 18 或以上版本，发布工具需要 Python 3.8 或以上版本，多平台打包还需要 Bash 和 `zip`。

在仓库根目录执行：

```bash
go mod download
go run ./src/cmd/server
```

原生服务仅监听本机 `127.0.0.1`。桌面环境自动打开页面；CI、SSH 和容器环境不自动打开浏览器。

在使用 Bash 和 Make 的环境下：

```bash
make build   # 生成 build/searchExcel
make start   # 启动已构建的原生程序
```

Windows PowerShell 可直接编译和启动：

```powershell
$env:CGO_ENABLED = "0"
go build -o build/searchExcel.exe ./src/cmd/server
.\scripts\start.bat
```

源码目录中的 `scripts/start.*` 与发布包中的启动脚本均运行原生程序。程序数据路径默认相对于工作目录，使用启动脚本时会切换到仓库或程序包根目录。

## 目录与职责

项目使用单一 Go 模块。原生程序和 Docker 镜像均从 `src/cmd/server` 构建，页面由 `resources/embed.go` 内嵌。

```text
src/
  cmd/server/             服务和 Windows 文件子进程的共同入口
  cmd/xlsverify/          XLS 对照验证工具
  app/                    服务装配、启动恢复、端口监听和停机
  config/                 默认值、配置加载与路径规范化
  handler/                HTTP 校验、请求响应和 Excel 导出
  service/                文件处理、资源调度、SQLite 索引和资料管理
  sse/                    任务互斥、进度广播与快照
  xlsimport/              XLS 解析、行显示值及独立转换输出
test/
  unit/                   按 app、service、sse、xlsimport 分类的单元测试
  integration/            HTTP、上传、下载、配置与启动脚本集成验证
  frontend/               页面交互测试
  release/                发布门禁及兼容构建工具测试
  compat/                 独立 Windows 检查工具和历史实测记录
  testdata/               合成工作簿与预期结果
resources/
  embed.go                Go 内嵌资源入口
  templates/              网页 HTML、教程和常见问题
  static/                 样式、浏览器兼容垫片和页面交互
configs/
  config.example.yaml     可选配置示例
scripts/                  原生启动、标准包、Windows 兼容包及发布工具
docs/                     开发、部署、发布和兼容验证文档
third_party/              XLS 模块许可、Win7 补丁和固定工具链配置
.github/workflows/        自动测试与发布
```

| 维护入口 | 主要职责 |
| --- | --- |
| `src/service/file.go`、`archive.go` | 接收 ZIP、限制递归解压规模并创建批次 |
| `src/service/indexer.go`、`index_plan.go`、`pipeline.go` | 识别待处理工作簿、复用未变更索引、分批写入 SQLite |
| `src/service/searcher.go`、`contains.go` | 精确匹配、批量包含匹配、按行去重和截取结果 |
| `src/service/batches.go`、`clear.go` | 批次统计、资料删除和中断恢复 |
| `src/service/scheduler.go`、`file_worker.go` | 资源采样、任务并发和 Windows 文件子进程协议 |
| `src/xlsimport/workbook.go`、`rows.go` | BIFF 解析、公式缓存和显示值，来源路径保持为 XLS 原件 |

### 数据流与恢复

1. 浏览器上传 ZIP。`handler` 接收文件，`service` 在隐藏的批次目录解压并检查长度和校验码。批次解压成功后整体发布，随后启动索引。Windows 的 ZIP 解压在子进程中执行。任务状态由 `sse` 广播，页面也可轮询状态接口。
2. 索引器读取工作簿并将行批量写入同一个 SQLite 事务。Windows 的 XLS 和 XLSX 读取共用子进程池，子进程只通过标准输入和输出传递请求、行数据和错误。
3. 查询从 SQLite 读取已提交的索引。等值匹配走索引，达到 4 个关键词的包含匹配集中扫描工作簿索引，再取出候选行。来源路径优先按资料库根目录保存，便于迁移。下载请求会检查目标位于资料目录内。
4. 重新整理按来源路径、大小和纳秒修改时间复用索引。对保留原大小和原修改时间的内容替换，可勾选“强制重读所有文件”。XLSX 在提取行前校验工作表 XML，以识别截断。可跳过的单文件错误会记录路径及原因，并撤销该文件的部分写入。数据库错误、取消或全部输入处理失败时，事务回滚并保留旧索引。
5. 清空资料与删除单批次先移动原件到暂存目录，再随 SQLite 事务写入提交标记。启动时按标记恢复未提交的原件或清理已提交的暂存内容。恢复遇到同名路径时保留暂存原件并报告错误。

### 源码与测试分工

- 公开接口、启动诊断和业务回归放入 `test/`，源码与测试分开提交。文件子进程协议和资源调度的私有边界通过 `src/service/*_test.go` 检查，Go 发布构建会排除这些文件。
- 合成资料放在 `test/testdata/`，其余测试数据在临时目录生成。`files/`、`data.db` 及 SQLite 辅助文件是运行数据，`build/` 是编译输出。
- 自维护代码的注释使用中文，着重说明失败处理、事务边界、兼容原因和性能取舍。Go 标识符、编译指令、格式规范中的字段名和原始许可声明保留原文。行为回归通过公开入口测试，测试专用请求与样本留在测试目录。

## 测试与检查

```bash
make test          # Go、网页、发布门禁全部测试
make test-go       # go test ./...
make test-web      # Node.js 页面交互测试
make test-release  # Python 发布门禁测试
make vet           # Go 静态检查
make check         # 全部测试和静态检查
make race          # Go 竞态检测
make fmt           # 格式化 Go 文件
make bench         # 合成样本的存储和并发基准
```

也可以不用 Make，直接执行：

```bash
go test ./...
go vet ./...
go test -race ./...
node --test test/frontend/*.test.cjs
python3 -m unittest discover -s test/release -p 'test_*.py'
```

竞态检测需要 Go 工具链支持的 C 编译环境，仅用于开发检查；正式构建始终使用 `CGO_ENABLED=0`，无需安装 C/C++ 编译器；CPU 和内存采样通过 gopsutil 调用系统接口，macOS 使用 purego。

转换器模糊测试：

```bash
go test ./test/unit/xlsimport -run '^$' -fuzz FuzzRecordStream -fuzztime 5s
```

跨平台构建和测试证据不同：程序包交叉编译成功，不代表所有目标架构均完成实机测试。Windows 启动器的 `cmd.exe` 和文件独占锁测试仅在 Windows 上实际运行。

Windows 7/10 共用构建仍处于兼容验证阶段，采用单独的构建脚本和临时 SDK 副本；不会修改开发者安装的 Go。方法、独立验证工具与尚未完成的实机检查见 [Windows 兼容验证](WINDOWS_COMPAT.md)。

## 可选配置

日常运行使用内置默认值。示例位于 [configs/config.example.yaml](https://github.com/lushi78778/searchExcel/blob/master/configs/config.example.yaml)，不会被自动当成运行配置。

```yaml
server:
  port: "8080"
paths:
  files_path: "./files"
database:
  path: "./data.db"
```

加载规则：

1. 有 `-config 路径` 时只读取指定文件，读取失败即报错。
2. 否则有 `CONFIG_PATH` 时只读取该文件，读取失败即报错。
3. 否则依次查找 `./config.yaml`、`./configs/config.yaml`，用于兼容已有部署。
4. 没有发现配置文件时使用内置默认值。相对数据路径以程序工作目录为基准。

```bash
go run ./src/cmd/server -config ./configs/config.example.yaml
```

| 环境变量 | 用途 |
| --- | --- |
| `CONFIG_PATH` | 自定义配置文件路径 |
| `WEB_DIR` | 使用本地 `resources/` 覆盖内嵌页面，便于开发 |
| `EXTRACT_WORKERS` | 手动固定解压并发，上限 8；默认自动调度 |
| `CONVERT_WORKERS` | 兼容转换接口的手动并发上限 8；网页导入使用 `INDEX_WORKERS` |
| `INDEX_WORKERS` | 手动固定索引读取并发，上限 16；默认自动调度 |
| `GOMEMLIMIT` | 显式设置 Go 运行时的内存软上限，主进程与子进程沿用该设置 |

默认按 CPU 执行槽、系统可用物理内存和 CPU 忙碌程度调度。执行槽取逻辑 CPU 与 Go 当前并行度的较小值，超过两个槽时留一个槽给网页、数据库与其他应用；逻辑 CPU 不等同于物理核心。

Pentium G3240、4 GB RAM 是调度参考配置。自动调度在双执行槽或不超过 4 GiB 内存的环境下为每个阶段最多分配 2 个任务。系统内存预留取 512 MiB 和总内存 20% 中较大者，每任务估算为解压 64 MiB、独立转换 384 MiB、索引 256 MiB。可用内存不足时并发降为 1，在途文件继续处理。未显式设置 `GOMEMLIMIT` 时，不超过 4 GiB 的环境对主进程和每个文件子进程分别使用 384 MiB 和 256 MiB 的 Go 内存软上限。

任务阶段开始时采样，之后在任务准入处最多每 2 秒采样一次。CPU 忙碌程度低于 85% 且内存有余量时，每次增加一个并发，直到阶段上限；高 CPU 使用率可能来自当前任务本身，因此不会仅因 CPU 饱和反复降速。采样失败保守回退，不据此增开任务。手动设置上述环境变量时固定并发，优先于自动策略。调度日志记录逻辑 CPU、执行槽、物理及可用内存、CPU 忙碌程度和选定并发。数据库仍保持单事务写入，增加读取并发不保证等比例提速。

端口只表示优先值：端口被占用会选择空闲端口，使用窗口实际显示的地址。

Windows 每个文件子进程一次处理一个请求，Go 并行度为 1，处理满 32 个请求或任务结束后退出。读取期间的进程中断会记录当前文件并跳过，后续文件可使用新进程。日志中的 PID 可用于核对系统事件。

## 主要接口

所有接口均为本地工具接口，不包含账号认证。

| 方法与路径 | 用途 |
| --- | --- |
| `GET /` | 页面 |
| `GET /api/system/status` | 任务快照、索引统计、目录可写性 |
| `GET /api/system/progress` | SSE 进度及重连快照 |
| `POST /api/upload/zip` | multipart 表单，文件字段名为 `file` |
| `POST /api/search` | 接收换行分隔关键词及匹配选项，按关键词返回命中行 |
| `POST /api/search/export` | 使用同样的查询条件生成 Excel，合并匹配结果中的来源表头 |
| `GET /api/download?path=...` | 下载来源文件，限制在资料目录内 |
| `POST /api/system/rebuild` | 启动增量整理任务 |
| `GET /api/system/batches` | 查看顶层批次及统计 |
| `POST /api/system/batches/delete` | 按 JSON 字段 `name` 删除指定批次及索引 |
| `POST /api/system/clear` | 清空资料库及搜索索引 |

搜索与 Excel 导出使用同一请求格式。

```json
{"query":"关键词1\n关键词2","contains":false,"ignore_case":false}
```

最多提交 100 个不同关键词，每个关键词最多返回 200 条命中。所有 `POST /api/*` 请求须携带 `X-Requested-With: searchExcel` 请求头；JSON 接口请求体上限为 256 KiB。上传或整理正在运行时，另一项管理操作会收到 HTTP 409，当前状态可通过状态接口获取。

## 构建与打包

```bash
./scripts/build.sh                 # 六个平台
./scripts/build.sh windows/amd64   # 指定一个平台
```

输出位于 `build/`。脚本会清理该目录，只应存放编译产物。`make clean` 也只删除 `build/`。

程序包包含可执行文件、启动脚本、README、`BUILD_INFO.json`、`docs/` 以及 `licenses/`（含 `go/`、`dependencies/`、`THIRD_PARTY.json` 与 `xlsimport/`）。XLS 模块提供参与构建的 Go 源码和许可；单元测试、合成样本、配置、用户资料和数据库不打入包内。

更多规则见 [发布指南](RELEASING.md)。
