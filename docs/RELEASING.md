# 构建与发布

[返回项目说明](../README.md) · [开发与测试](DEVELOPMENT.md)

本页供维护者使用。普通用户只需下载程序包并运行启动脚本。

Windows 7/10 共用构建目前通过 `windows-compat.yml` 手动生成试用附件，不修改正式发布门禁。该流程使用固定源码补丁交叉编译，并在 Windows Server 2022 运行独立功能检查；不能替代 Win7、Win10 实机验收。详见 [Windows 兼容验证](WINDOWS_COMPAT.md)。

## 本地补丁迭代

每个补丁版本对应一项可独立验证的改动。先跑相关回归，再提交并打 `vX.Y.Z` 标签。本地提交和标签作为测试、构建及回溯的版本依据。公开试用与正式发布按各自流程执行。

## 全平台预发布

预发布使用 `vX.Y.Z-rc.N` 标签。以下命令以采用版本化打包流程的新标签为例，从同一个标签运行跨平台检查和 Windows 兼容工作流。

```bash
tag=v2.8.22-rc.1
gh workflow run ci.yml --ref "$tag"
gh workflow run windows-compat.yml --ref "$tag"
```

1. 在 RC 标签的干净检出中构建并校验六个平台的标准包。

   ```bash
   SEARCH_EXCEL_VERSION="$tag" SEARCH_EXCEL_STATUS=prerelease bash scripts/build.sh
   python3 -B scripts/release.py verify build --version "$tag" --status prerelease --commit "$(git rev-parse HEAD)"
   ```

2. 取回同一次兼容工作流的两个 ZIP、`SHA256SUMS` 和 `windows-check-report.json`。核对 `BUILD_INFO.json` 的提交、工作区状态和主程序 SHA-256，确认运行报告中的程序哈希相同。
3. 汇总八个 ZIP 的校验清单，创建预发布草稿并上传附件。核对草稿对应的标签，以及 GitHub 返回的附件名称、大小和 SHA-256，再公开预发布。归档共包含八个 ZIP、校验清单和 Windows 检查报告。

使用 GitHub CLI 时，将发布标记设为 `--prerelease --latest=false`。

同一个带 `windows_amd64_win7_preview.zip` 后缀的包面向 Win7 SP1 / Win10 64 位测试。验证报告需区分开发构建、最终标签构建、虚拟机功能测试和实体机性能测试。

## 日常检查

提交到 `master` 或创建 PR 时，`ci.yml` 在 Windows、macOS、Linux 运行无 CGO 测试、静态检查及原生构建；macOS 使用 `macos-15-intel`，Linux 另外运行全模块竞态检测、发布门禁、前端交互测试与原生开发包校验。

## 版本触发规则

采用正常的 `x.y.z` 迭代：

- `v2.2.0 → v2.3.0`、`v2.3.0 → v3.0.0`：自动构建并发布。
- `v2.3.0 → v2.3.1`：补丁更新，不触发自动发布。
- 预发布标签、重复版本、倒退版本不自动发布。
- 标签可带 `v` 前缀，也可使用纯数字三段版本；自动发布的 `z` 必须为 `0`，补丁版本须显式手动发布。

推送新的主/次版本标签即可触发 `release.yml`。工作流读取全部正式标签并按数值比较，只有主版本或次版本增长时继续。

补丁版需要同时交付 Win7 兼容附件时，可从同一标签手动构建六个 `stable` 标准包，并运行 `windows-compat.yml` 获取两个 `preview` 包和运行报告。校验各自产物后合并 ZIP 的 SHA-256 清单，所有附件在同一个正式发布草稿中通过校验后再公开。

## 产物名称和状态

版本化构建需要 Git、Go、Python 3.8+ 和 ZIP 工具，并从标签的干净检出执行。

| 状态 | 适用产物 | 文件名示例 |
| --- | --- | --- |
| `stable` | 正式版标准包 | `searchExcel_v2.8.22_stable_linux_amd64.zip` |
| `prerelease` | RC 标签的标准包、兼容包与自检包 | `searchExcel_v2.8.22-rc.1_prerelease_windows_amd64_win7_preview.zip` |
| `preview` | 普通标签的 Win7 兼容试用包及自检包 | `searchExcel_v2.8.22_preview_windows_amd64_win7_preview.zip` |
| `development` | 无标签的标准包 | `searchExcel_linux_amd64.zip` |

无标签的兼容试用包也沿用短文件名，包内状态为 `preview`。每个程序包内的 `BUILD_INFO.json` 记录版本、状态、平台、类型、源码提交、工作区状态及二进制 SHA-256。程序支持 `--version`，ZIP 解压目录和启动器入口沿用原有名称。历史版本沿用其原始附件命名。

## 发布过程

1. 检查版本门禁，并从该标签读取待构建代码。
2. 在 Windows、macOS、Linux 测试目标标签，全部通过后构建六个平台的原生 ZIP。
3. 校验六个包的文件名、内部版本与状态、目标平台、标签提交、二进制 SHA-256、许可清单及数据排除规则，生成 `SHA256SUMS`。
4. 从标签内的 `docs/RELEASE_NOTES.md` 生成发布说明，保留免责声明并附本次提交记录。
5. 创建草稿，上传六个 ZIP 和校验文件，通过 GitHub API 核对附件名称、大小和 SHA-256 后公开 Release。已公开的版本不会被重跑覆盖。

仅发布任务获得 `contents: write`；测试和构建只获得读取权限。使用仓库自带的 `GITHUB_TOKEN`，不需要额外保存个人 token。

## 首次接入或重跑

从已包含版本化打包流程的标签重跑时，在 GitHub Actions 的“构建与发布版本”中填写目标标签，构建将使用该标签的代码。

也可执行：

```bash
gh workflow run release.yml --ref master -f tag=v2.9.0
```

手动运行默认也跳过补丁版本。需要发布补丁修复时，显式启用 `allow_patch`，且版本必须高于已有正式标签；推送补丁标签仍不会触发自动发布：

```bash
gh workflow run release.yml --ref master -f tag=v2.8.22 -f allow_patch=true
```

本地检查发布策略：

```bash
python3 -m unittest discover -s test/release -p 'test_*.py'
python3 scripts/release.py check v2.3.0
```
