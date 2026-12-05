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

最后一条命令显示主机映射端口。比如输出 `127.0.0.1:32768`，在 Docker 主机本机浏览器访问 `http://127.0.0.1:32768`。容器内部使用 8080，主机端口由 Docker 自动分配，容器不会自动打开浏览器。

首次部署必须先创建 `data.db` 文件，避免单文件挂载被 Docker 创建成目录。如果它已被误建成目录，请先停止容器并检查内容，再自行处理，勿直接删除不明数据。

[Docker Compose 配置](https://github.com/lushi78778/searchExcel/blob/master/docker-compose.yml) 默认仅在主机回环地址发布端口。需要远程访问时，应通过具备访问限制、认证和传输保护的反向代理提供服务。本工具没有内置账号、权限隔离或 HTTPS。

## 数据位置

| 主机 | 容器内 |
| --- | --- |
| `./files/` | `/app/files/` |
| `./data.db` | `/app/data.db` |

备份前先用 `docker compose stop` 正常停止服务，再一起备份主机上的 `files/` 和 `data.db`。SQLite 的 `data.db-wal`、`data.db-shm` 可能位于容器内的 `/app/`，默认 Compose 只挂载数据库主文件。容器异常退出时，先保留原容器和辅助文件，再排查或恢复数据库。重建镜像会继续使用这两个主机挂载。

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
GO_IMAGE=golang:1.26.11-alpine \
RUNTIME_IMAGE=alpine:3.22 \
GOPROXY=https://proxy.golang.org,direct \
docker compose up -d --build --wait
```

这些版本是当前仓库中的构建默认值，不表示外部镜像源始终可用。运行镜像只携带 Go 程序、第三方许可清单与 `xlsimport` 源码，不安装 LibreOffice、Office、字体组件或 C/C++ 转换工具。

Compose 默认按容器与主机资源自动调度。网页上传和重新整理使用解压与索引并发设置。

```bash
EXTRACT_WORKERS=2 INDEX_WORKERS=2 docker compose up -d --wait
```

容器有目录写入问题时，检查主机目录权限及 Docker 的文件共享设置。其他可选配置见 [开发指南](DEVELOPMENT.md)。
