# 内置纯 Go XLS 导入与转换

[返回项目说明](../README.md) · [开发与测试](DEVELOPMENT.md)

网页上传和重新整理使用 `ReadFile` 读取旧版表格，由 `WalkRows` 把显示值和行号传给索引服务。实现采用纯 Go，宏和公式代码均不会执行。

## 来源与许可

维护移植代码时，请按文件保留 SPDX 标识和上游来源，归档方式见 [第三方许可与代码来源](THIRD_PARTY.md)。

参考 LibreOffice 的 XLS 导入逻辑，移植记录读取、Unicode 续段及数值格式处理，不移植完整 Calc 引擎。固定参考版本与来源文件见 [NOTICE](../third_party/xlsimport/NOTICE)。

`src/xlsimport/` 使用 MPL-2.0，保留原始 Apache-2.0 历史声明。原生包和 Docker 镜像提供参与构建的 Go 源码及许可证；`mscfb`、`excelize` 等依赖保持各自许可。本模块不是 LibreOffice 官方发布，也没有获得其背书。

## 支持范围

- OLE 容器或裸 BIFF 流中的 BIFF5/7/8，以及已实现的早期 BIFF 兼容记录。
- 多工作表、稀疏坐标、共享字符串、CONTINUE 续段、多代码页、常见数值和日期时间格式。
- 公式已有的数字、字符串、布尔及错误缓存；不重新计算公式。
- Excel 默认保护密码的已实现解密方式；不接受用户自定义打开密码。
- 通过内容识别常见的 `.xlsx`、Excel 2003 XML（SpreadsheetML）、HTML 表格伪装 `.xls`。
- 打印机设置、视图、绘图等与单元格值无关的已知元数据按记录长度跳过；图表或模块子流不作为数据表导入。

索引保存来源工作表、行号和单元格显示值。公式以已有缓存作为显示值，搜索结果下载原始 `.xls`。独立对照工具从 `src/cmd/xlsverify/` 运行，通过值工作簿与参考 XLSX 比较显示值。

地区格式、公式缓存和第三方写入方式可能影响显示值。格式回退不等于与所有 Excel 或 LibreOffice 版本的显示结果完全一致。

## 资源限制

| 项目 | 上限 |
| --- | --- |
| XLS 文件与 Workbook 数据流 | 各 64 MiB |
| 工作表 | 256 个 |
| 数据单元格 | 200 万个 |
| 共享字符串 | 50 万条 |
| 对照工具参考 XLSX 解压量 | 64 MiB |

## 整理时怎样处理失败

- XLS 和 XLSX 共用索引读取并发限制。
- 整理时识别旧版本 `.converted` 标记，仅索引对应的 XLS 原件，旧转换文件保留在原目录。
- 单个文件无法访问、无法解析、格式不支持或超出读取限制时，记录路径与具体原因，跳过并继续其余文件。
- “缺少 Workbook 数据流”等是解析器返回的原因，不代表程序已判断文件是否有病毒。解析失败的原件保留。
- 读取中途失败会撤销该文件的部分索引。没有任何文件成功时，不用空结果覆盖原有索引。
- 数据库、写盘等系统错误与任务取消仍使用事务保护，必要时中止任务。系统级失败的新批次可能隔离到 `files/.failed/`。

## 测试与对照

单元测试与模糊测试位于 `test/unit/xlsimport/`，合成样本位于 `test/testdata/xls/`，不含用户录入资料。

```bash
go test ./test/unit/xlsimport
go test ./test/unit/xlsimport -run '^$' -fuzz FuzzRecordStream -fuzztime 5s
```

已覆盖中文、前导零、长编号、数值格式、日期时间、长字符串续段、稀疏坐标、公式缓存、默认保护密码、替代文件格式、损坏输入和取消操作。

需要比较显示值时，先自行用 LibreOffice 或 Excel 将同一份 XLS 另存为参考 XLSX，再运行：

```bash
go run ./src/cmd/xlsverify -xls /path/source.xls -reference /path/reference.xlsx
```

对照工具不会调用外部软件，按工作表、坐标与显示值比较，JSON 只报告数量和前 100 个差异位置，不输出单元格内容。退出码：`0` 一致，`1` 有差异，`2` 不支持、超限或运行失败。

历史对照记录：2026-12-02 曾使用本机 LibreOfficeDev 26.8.0.0.alpha0，对合成样本的 41 个位置进行显示值比对并一致。该记录只说明所用样本与参考版本，不能证明所有工作簿均兼容。

发布流程在 Windows、macOS、Linux 运行目标版本测试，交叉编译六个平台程序包。Windows 启动器及文件独占锁测试在 Windows CI 实际执行；其他架构的交叉编译不能替代实机验收。当前验证范围也见 [发布说明](RELEASE_NOTES.md)。
