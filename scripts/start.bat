@echo off
chcp 65001 >nul
cd /d "%~dp0.."
if exist searchExcel.exe (
  searchExcel.exe
  if errorlevel 1 pause
  exit /b
)
if exist build\searchExcel.exe (
  build\searchExcel.exe
  if errorlevel 1 pause
  exit /b
)
echo 未找到搜表程序。请下载 Windows 原生程序包，解压后运行包内的 start.bat。
echo 源码开发者可先编译 cmd/server，再运行本脚本。
pause
exit /b 1
