# Excel 数据检索工具 (searchExcel)

一个使用 Go 语言开发的高效 Excel 数据检索工具。

本工具旨在解决从海量、多层嵌套的 Excel 文件（兼容 `.xls` 与 `.xlsx`）中快速检索特定信息（如身份证号）的难题。其核心原理为“一次索引，多次搜索”，通过预先将文件内容构建为本地 SQLite 数据库，实现毫秒级的高速查询。

本来想做web版本，后来想想凑活用吧，如果这个工具能帮到大家就好，这个纯离线的方案很适合政府使用，我要处理的其实也是全市的某方面的数据，约有60余万行，太多了啊。

有bug请提Issue，我会修的。需要新功能请提Issue，视情况开发。欢迎贡献。
---

## 功能特性

- **递归扫描**：自动扫描指定根目录下所有层级的子目录。
- **格式转换**：内置 `convert.sh` 脚本，调用 LibreOffice 命令行模式批量修复并转换旧 `.xls` 文件为现代化的 `.xlsx` 格式。
- **数据库索引**：将文件内容完整提取到本地 SQLite 数据库 (`data_index.db`)，并为关键字段建立索引。
- **高速搜索**：基于索引数据库进行搜索，响应速度快。
- **多功能命令**：提供 `index`、`search`、`stats` 等多种命令。
- **交互式菜单**：直接执行程序可进入用户友好的交互式菜单模式，易于上手。
- **跨平台编译**：采用纯 Go 数据库驱动，无 CGO 依赖，可轻松在 macOS/Linux 上交叉编译生成 Windows `.exe` 可执行文件。

---

## 环境要求

1.  **Go**: `1.22` 或更高版本。 ([官网下载](https://golang.org/dl/))
2.  **LibreOffice**: (可选，但强烈建议) 用于批量修复和转换旧的 `.xls` 文件。 ([官网下载](https://www.libreoffice.org/download/download-libreoffice/))

---

## 项目结构
```
searchExcel/
├── files/              # 存放所有来源 Excel 文件
├── convert.sh          # (macOS/Linux) 批量转换 .xls 的脚本
├── main.go             # 程序主源码
├── go.mod              # Go 模块文件
├── data_index.db       # (自动生成) 索引数据库
├── searchExcel.exe     # (自动生成) Windows 可执行文件
└── searchExcel_mac     # (自动生成) macOS 可执行文件
```

## 使用方法

1.  **准备文件**：将所有待处理的 Excel 文件放入 `files` 目录。

2.  **(可选) 转换格式**: 若存在 `.xls` 文件，建议执行此步骤。
    ```bash
    # 赋予脚本执行权限 (仅需一次)
    chmod +x convert.sh
    # 执行转换
    ./convert.sh
    ```

3.  **同步依赖**: 在项目根目录执行，Go 将自动下载所需库。
    ```bash
    go mod tidy
    ```

4.  **编译程序**:
    * **编译 macOS/Linux 版**:
      ```bash
      go build -o searchExcel_mac .
      ```
    * **交叉编译 Windows 版**:
      ```bash
      GOOS=windows GOARCH=amd64 go build -o searchExcel.exe .
      ```

5.  **构建索引**: **(首次使用或更新文件后必须执行)**
    * macOS/Linux: `./searchExcel_mac index`
    * Windows: `.\searchExcel.exe index`

6.  **执行程序**:
    * **交互模式**:直接执行 `./searchExcel_mac` 或双击 `searchExcel.exe`。
    * **命令模式**: 执行 `./searchExcel_mac search <ID>` 或 `./searchExcel_mac stats`。

---

## 数据更新

当 `files` 目录中有新文件加入时，请依次重新执行 **步骤 2 (转换)** 和 **步骤 5 (索引)**，即可将新数据纳入搜索范围。