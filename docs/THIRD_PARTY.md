# 第三方许可与代码来源

此页记录搜表构建时使用的第三方组件、仓库内的移植代码和提交要求。许可证的适用范围以各组件原文和源码声明为准；仓库目前没有为其余代码给出统一的项目级许可证。

| 范围 | 来源与许可 | 交付方式 |
| --- | --- | --- |
| XLS 导入及对照工具 `src/xlsimport/`、`src/cmd/xlsverify/` | 输入流、解密、工作簿与格式表移植参考 LibreOffice；Go 文件沿用 MPL-2.0，保留上游 Apache-2.0 历史声明。Excelize 语言格式表也是格式转换的参考。 | 随包提供 `licenses/xlsimport/` 下的两份许可、来源说明与实际交付的导入 Go 源码。对照工具源码在仓库，随原生包发布的可执行程序为搜表主程序。 |
| Win7 兼容构建补丁 | XTLS/go-win7，固定提交 `9dd0f3fda3ebea6a7a983ce03e95281467d653f0`，BSD-3-Clause。上游补丁原文、许可与 SHA-256 查询方法见仓库的 `third_party/go-win7/`。 | 兼容主程序包和自检包附带 `licenses/go-win7/`，其中包含补丁、许可和来源说明。 |
| Go 标准库和运行时 | 以用于构建的 Go SDK 的原始许可为准。 | `licenses/go/` 包含原始许可及工具链提供的相关声明。 |
| Gin、Excelize、mscfb、SQLite Go 移植及其他链接的 Go 模块 | 以具体构建目标记录的模块版本和上游许可为准。 | `licenses/dependencies/` 按 Go 模块路径保留许可和其他声明。 `licenses/THIRD_PARTY.json` 记录实际链接的模块、版本和对应材料。 |

XLS 移植参考固定在 LibreOffice 提交 `fe2b90ec4bb3d6adde67bcfe18adae350399380b`。各文件参考范围如下。 [Mozilla MPL 2.0](https://www.mozilla.org/en-US/MPL/2.0/) · [Apache License 2.0](https://www.apache.org/licenses/LICENSE-2.0)

- `stream.go` 的记录流、字符串续段与代码页参考 `xistream.cxx`、`xicontent.cxx`、`xltools.cxx`，`decrypt.go` 的记录级解密参考 `xicontent.cxx` 和 `xistream.cxx`。
- `workbook.go` 的工作簿、工作表及 BIFF 记录分派参考 `read.cxx`、`impop.cxx`、`xicontent.cxx`、`xistyle.cxx`。`xlsx.go` 的内置数值格式参考 LibreOffice `xlstyle.cxx` 与 Excelize `numfmt.go` 的 `langNumFmt`。
- `textfmt.go` 对齐 Calc 对不同 `.xls` 容器的识别行为。`rows.go`、`compare.go` 和 `src/cmd/xlsverify/` 分别提供索引输出、结果比较和本地验证，沿用 XLS 模块的许可声明。原始上游路径和历史声明见仓库的 `third_party/xlsimport/NOTICE`，包内位置为 `licenses/xlsimport/NOTICE`。

## 增加第三方源码或移植代码

1. 记录上游项目、固定提交或版本、原始路径和本地文件映射。在受许可约束的源文件保留完整的已有文件头，补充准确的 SPDX 标识与说明。已有 NOTICE、版权或修改声明随代码保留。
2. 将原始许可和 NOTICE 连同来源说明放入相应的 `third_party/` 子目录，更新本页。上游补丁保持原样，搜表自己的改动使用单独提交或补丁记录。
3. 检查相应发行方式的随包材料。原生包和 Docker 镜像运行 `scripts/licensebundle/`，依照实际二进制的 Go 构建信息复制模块许可；Win7 兼容包另附兼容补丁。更新依赖后检查清单与 ZIP 内的文件。Docker 基础镜像和其中的系统包按各自发布方提供的材料管理。 [Alpine 包索引](https://pkgs.alpinelinux.org/packages)
