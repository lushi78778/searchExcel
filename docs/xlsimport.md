# 内置纯 Go XLS 导入与转换

本模块随搜表维护，不单独建立项目。正式上传、整理和原生程序包直接使用内置转换；运行路径没有 LibreOffice 调用或自动回退。Docker 运行镜像也不再安装 Office 或字体组件。

## 实现约束

- 新模块全部使用 Go，禁止加入 C/C++ 源码、CGO、DLL 或其他原生桥接库。
- 参考 LibreOffice 的 XLS 导入逻辑，逐步移植记录读取、Unicode 续段和格式处理，不移植完整 Calc 引擎。固定来源与许可见 [NOTICE](../third_party/xlsimport/NOTICE)。
- 复用已有纯 Go 依赖 `mscfb` 读取 OLE、`excelize` 写入 XLSX，无需新增 Office 运行时。
- 准确和兼容优先，体积在结果可验证后权衡；不以截断字符串或跳过无法确定的数据来换取成功状态。

## 当前范围

支持未加密 OLE 容器及裸流中的 BIFF8 与 BIFF5/7（含代码页解码）工作簿，读取多工作表与稀疏坐标；处理 SST/CONTINUE、LABEL/LABELSST、RSTRING、NUMBER、RK/MULRK、BOOLERR、早期 BIFF 单元格记录，以及公式已保存的数字、字符串、布尔、错误和空字符串 (`0x03`) 缓存。支持 1900/1904 日期系统、`COUNTRY` 地区内置格式映射（货币 `5~8` 与东亚日期时间 `27~36`/`50~58`）和常见中文颜色自定义格式，将数值格式交给 Excelize 生成显示值。

输出是用于检索的**值工作簿**，保留单元格原位置、内容与数值格式；不会恢复公式表达式、合并范围、图片、宏或版式。对齐 LibreOffice `read.cxx` / `impop.cxx` / `xistream.cxx` / `xistyle.cxx` / `xlstyle.cxx` 行为：按记录长度越过打印机设置 (`0x004D PLS`) 及续段、视图、绘图等非值元数据记录，跳过内嵌子流与图表/模块页，重复单元格后写覆盖先写，缺失或无法识别的格式回退为 General 而不中断整表导入。加密文件或非二进制伪装 XLS（如 HTML/XML）仍会拒绝并保留原件。

资源限制：文件及 Workbook 流各不超过 64 MiB，最多 256 个工作表、200 万个数据单元格、50 万条共享字符串。对照工具的 XLSX 解压总量上限为 64 MiB。输出不会覆盖已有文件。

## 验证方法

```bash
go test ./tests/...
CGO_ENABLED=0 go build ./cmd/xlsverify
```

先用现有 LibreOffice 或 Excel 将同一个 XLS 转为参考 XLSX，再对照：

```bash
go run ./cmd/xlsverify -xls /path/source.xls -reference /path/reference.xlsx
```

工具独立进行 Go 转换，按工作表名称、顺序、单元格坐标与显示值逐项核对。JSON 报告包含差异数量和前 100 个差异位置，不包含单元格内容。退出码：`0` 一致，`1` 有差异，`2` 不支持、超限或运行失败。不会修改源文件或参考文件，也不会调用 LibreOffice。

`testdata` 仅存放合成工作簿的 gzip/base64 和预期结果，无用户录入数据。样本包含中文、前导零、长编号、小数、百分比、科学计数、日期时间、布尔、换行、特殊字符、跨续段长文本、稀疏坐标与公式缓存；另有损坏输入、取消和续段编码切换测试。

2026-12-02 首轮验证：在 macOS 上与本机 LibreOfficeDev 26.8.0.0.alpha0 生成的参考结果对照，合成样本的 41 个位置显示值一致；全项目测试、竞态检测与静态检查通过；记录流完成 3 秒模糊测试。Windows amd64/arm64 对照工具在 `CGO_ENABLED=0` 下交叉编译通过，依赖中没有参与编译的 C/C++ 文件。以上不代表已在 Windows 实机运行，也不代表其他 LibreOffice 版本或全部 XLS 文件均已兼容。

2026-12-02 接入验证：正式程序在无外部工具的 `PATH` 下完成递归 ZIP 上传、两个 XLS 转换、6 条搜索命中、下载、源文件哈希核对、坏批次隔离和重建。`CGO_ENABLED=0 go test ./...`、全项目竞态检测和静态检查通过，记录流完成 5 秒模糊测试。Docker 轻量镜像亦完成构建与同一套端到端验证，确认运行镜像不含 LibreOffice。原生程序包覆盖 Windows/macOS/Linux 的 amd64/arm64；这些构建结果不代表 Windows 已实机验证。

## 正式整理行为与兼容边界

- 每个转换协程逐个处理文件，`CONVERT_WORKERS` 默认 2，最大 4。
- 转换成功后写入 `.converted` 标记，重复整理复用结果；同名 XLSX 不会被覆盖。
- 任一文件失败即阻止本批次入库，原 XLS 保留；重建失败保留旧索引，失败上传隔离到 `.failed`。
- 1900/1904 日期和明确的自定义格式按源文件处理；通用内置格式使用 Excelize 的默认定义，不根据本机 Office 的语言重新本地化。参考工具若改写地区格式，显示的 `AM/PM` 与“上午/下午”可能不同。
- 不保证加密、早期 BIFF、HTML/XML 伪装 XLS、未支持的记录及地区格式可读，也不重新计算公式或运行宏。无法确定的数据会明确报错，建议先在 Excel 中另存为 `.xlsx`。
- Windows amd64/arm64 使用 `CGO_ENABLED=0` 构建，运行无需 LibreOffice；Windows 实机验证仍需补充，不能以交叉编译代替。

后续继续补充不同来源的工作簿、地区格式和边界文件，并比较处理耗时、峰值内存与程序包体积。

本目录 Go 源码采用 MPL-2.0，保留参考代码的 Apache 历史声明；原生包与 Docker 镜像均包含许可正文、来源声明及受 MPL 约束文件的 Go 源码。
