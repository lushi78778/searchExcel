@echo off
setlocal DisableDelayedExpansion
chcp 65001 >nul
cd /d "%~dp0"
if not exist "searchExcel.exe" goto missing
".\searchExcel-check.exe" -program ".\searchExcel.exe"
set "check_exit=%errorlevel%"
echo.
pause
exit /b %check_exit%
:missing
echo Copy searchExcel-check.exe and check.bat next to searchExcel.exe first.
pause
exit /b 1
