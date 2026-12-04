# 开发指南

[返回项目说明](../README.md) · [部署](DEPLOYMENT.md) · [构建与发布](RELEASING.md)

## 环境与入口

服务及转换器使用纯 Go，开发需要 Go 1.26.11 或以上版本。完整测试另需 Node.js 18 或以上版本、Python 3.8 或以上版本；多平台打包脚本需要 Bash、Go 和 `zip`。普通用户运行程序包无需安装这些开发工具。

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

保持单一 Go 模块，按业务源码、全部测试和页面资源分开存放。[Go 模块布局文档](https://go.dev/doc/modules/layout) 提供组织建议，目录名称按本项目约定。

```text
src/
  cmd/server/             服务入口
  cmd/xlsverify/          XLS 对照验证工具
  app/                    服务装配、监听端口与停止流程
  config/                 默认值、配置加载与路径规范化
  handler/                HTTP 路由、请求与响应
  service/                ZIP、转换调度、索引、搜索及错误分类
  sse/                    任务互斥、进度广播与快照
  xlsimport/              纯 Go XLS 解析及值工作簿输出
test/
  unit/                   按 app、service、sse、xlsimport 分类的单元测试
  integration/            HTTP、上传、下载、配置与启动脚本集成验证
  frontend/               页面交互测试
  release/                发布版本规则测试
  testdata/               合成工作簿与预期结果
resources/
  embed.go                资源内嵌声明，不包含业务或测试逻辑
  templates/              HTML
  static/                 CSS 与 JavaScript
configs/
  config.example.yaml     可选配置示例
scripts/                  原生启动、多平台打包及发布工具
docs/                     使用边界、开发、部署和发布说明
third_party/              转换模块来源和许可证
.github/workflows/        自动测试与发布
```

公开接口测试放在 `test/` 下；文件子进程协议与资源调度的包内测试位于 `src/service/`，验证未导出的进程及调度边界。合成样本统一放在 `test/`，`resources/` 不包含测试文件。服务层与转换器的测试使用临时目录或合成样本，不读取运行目录中的用户表格。`files/`、`data.db` 及其日志、`build/` 均为运行产物，不进入 Git 或发布包。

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

页面通过 `resources/embed.go` 内嵌到程序中，不需要构建前复制或运行时寻找资源目录。该声明与资源放在一起，遵循 Go `embed` 的路径规则。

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

默认按 CPU 执行槽、系统可用物理内存和 CPU 忙碌程度调度。执行槽取逻辑 CPU 与 Go 当前并行度的较小值，超过两个槽时留一个槽给网页、数据库与其他应用；逻辑 CPU 不等同于物理核心。

最低调度参考为 Pentium G3240、4GB RAM。双核或不超过 4 GiB 内存的环境，各阶段最多 2 个任务。4 GiB 环境的解压和索引读取从最多 2 个任务开始。自动模式为系统保留至少 512 MiB 或物理内存的 20%（取较大值），按解压 64 MiB、转换 384 MiB、索引读取 256 MiB 的每任务估算控制新增并发。内存不足时降至 1 个任务，在途文件正常完成；这些估算不是任意工作簿的硬内存上限，也不代表最低配置已完成实机验收。

任务阶段开始时采样，之后在任务准入处最多每 2 秒采样一次。CPU 忙碌程度低于 85% 且内存有余量时，每次增加一个并发，直到阶段上限；高 CPU 使用率可能来自当前任务本身，因此不会仅因 CPU 饱和反复降速。采样失败保守回退，不据此增开任务。手动设置上述环境变量时固定并发，优先于自动策略。调度日志记录逻辑 CPU、执行槽、物理及可用内存、CPU 忙碌程度和选定并发。数据库仍保持单事务写入，增加读取并发不保证等比例提速。

端口只表示优先值：端口被占用会选择空闲端口，使用窗口实际显示的地址。

主进程负责网页、SQLite 和 ZIP 解压。解压条目先写入临时目录，核对长度和 ZIP 校验码后再移动到目标位置。Windows 构建的 XLS 和 XLSX 读取共用子进程池。每个子进程一次处理一个文件，Go 并行度限制为 1，处理满 32 个请求或本轮导入完成后退出。子进程在处理期间退出时，任务记录文件名、阶段和退出状态，丢弃该文件的半成品或部分索引，并使用新的子进程继续。日志中的主进程与子进程 PID 可与系统事件核对。

重新整理按来源路径、文件大小和纳秒修改时间判断是否复用索引。变化的文件在提交前复查大小和修改时间，文件索引与记录的文件信息在同一事务内提交。替换资料时若文件内容变化，大小和修改时间都保持原值，整理会复用旧索引。

## 主要接口

所有接口均为本地工具接口，不包含账号认证。

| 方法与路径 | 用途 |
| --- | --- |
| `GET /` | 页面 |
| `GET /api/system/status` | 任务快照、索引统计、目录可写性 |
| `GET /api/system/progress` | SSE 进度及重连快照 |
| `POST /api/upload/zip` | multipart 表单，文件字段名为 `file` |
| `POST /api/search` | JSON：`{"query":"关键词1\n关键词2"}` |
| `GET /api/download?path=...` | 下载来源文件，限制在资料目录内 |
| `POST /api/system/rebuild` | 重新扫描资料并建立索引 |
| `POST /api/system/clear` | 删除上传资料和索引，不可撤销 |

单文件无法访问或解析时记录原因并继续；读取中途失败会撤销该文件的部分索引。没有任何文件成功时保留旧索引。数据库、写盘等系统错误和取消操作仍触发事务保护。

## 构建与打包

```bash
./scripts/build.sh                 # 六个平台
./scripts/build.sh windows/amd64   # 指定一个平台
```

输出位于 `build/`。脚本会清理该目录，只应存放编译产物。`make clean` 也只删除 `build/`。

程序包包含可执行文件、启动脚本、README、`docs/` 和 `licenses/xlsimport/`。转换模块提供参与构建的 Go 源码和许可；单元测试、合成样本、配置、用户资料和数据库不打入包内。

更多规则见 [发布指南](RELEASING.md)。
