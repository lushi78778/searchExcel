@echo off
chcp 65001 >nul
cd /d "%~dp0"
where docker >nul 2>nul
if errorlevel 1 goto docker_missing
docker info >nul 2>nul
if errorlevel 1 goto docker_missing
if exist "data.db\" (
  echo data.db 应是文件，目前是目录。请先备份并检查该目录后重试。
  pause
  exit /b 1
)
if not exist files mkdir files
if not exist data.db type nul >data.db
echo 正在启动搜表，首次运行需要下载镜像，请稍候…
docker compose up -d --build --wait
if errorlevel 1 (
  echo 启动未完成，请检查上方提示。
  pause
  exit /b 1
)
start "" "http://127.0.0.1:8080"
echo 停止服务：docker compose down
pause
exit /b 0
:docker_missing
echo 请先安装并打开 Docker Desktop，等待启动完成后重试。
pause
exit /b 1
