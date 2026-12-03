# 部署指南

[返回项目说明](../README.md) · [开发与配置](DEVELOPMENT.md)

普通用户直接使用原生程序包，无需 Docker。本页供已有 Docker 环境的维护者使用；`scripts/start.*` 不会调用 Docker。

## 首次 Docker 部署

在源码仓库根目录执行以下 Bash 命令：

```bash
mkdir -p files
[ -e data.db ] || touch data.db
docker compose up -d --build --wait
docker compose port search-excel-app 8080
```

最后一条命令显示主机映射端口。比如输出 `0.0.0.0:32768`，在 Docker 主机本机浏览器访问 `http://127.0.0.1:32768`。容器内部使用 8080，主机端口由 Docker 自动分配；容器不会自动打开浏览器。

首次部署必须先创建 `data.db` 文件，避免单文件挂载被 Docker 创建成目录。如果它已被误建成目录，请先停止容器并检查内容，再自行处理，勿直接删除不明数据。

[Docker Compose 配置](https://github.com/lushi78778/searchExcel/blob/master/docker-compose.yml) 默认会将映射端口发布到主机网络接口。只供本机使用时，可将 `ports` 改为：

```yaml
ports:
  - "127.0.0.1::8080"
```

远程或局域网部署应自行配置访问限制、认证和传输保护。本工具没有内置账号、权限隔离或 HTTPS。原生程序仅监听本机地址，不能直接使用另一台电脑访问其 `127.0.0.1`。

## 数据位置

| 主机 | 容器内 |
| --- | --- |
| `./files/` | `/app/files/` |
| `./data.db` | `/app/data.db` |

正常停止容器后再备份这些数据；重建镜像或容器不会自动清空上述挂载。保留数据库辅助日志（若有），不要在整理过程中手动删除文件或强制结束进程。

## 常用命令

```bash
docker compose ps
docker compose logs -f
docker compose port search-excel-app 8080
docker compose down
```

Make 入口：`make docker-up` 会先准备数据路径再启动；`make docker-down`、`make docker-logs` 分别用于停止和查看日志。

## 镜像源与协程

Compose 默认沿用 DaoCloud 镜像源和 Go 国内代理，构建参数可以切换为官方源：

```bash
GO_IMAGE=golang:1.24.5-alpine \
RUNTIME_IMAGE=alpine:3.22 \
GOPROXY=https://proxy.golang.org,direct \
docker compose up -d --build --wait
```

这些版本是当前仓库中的构建默认值，不表示外部镜像源始终可用。运行镜像只携带 Go 程序与许可源码，不安装 LibreOffice、Office、字体组件或 C/C++ 转换工具。

降低并发的示例：

```bash
EXTRACT_WORKERS=2 INDEX_WORKERS=2 CONVERT_WORKERS=1 docker compose up -d --wait
```

容器有目录写入问题时，检查主机目录权限及 Docker 的文件共享设置。其他可选配置见 [开发指南](DEVELOPMENT.md)。
