@echo off
setlocal DisableDelayedExpansion
chcp 65001 >nul
cd /d "%~dp0"
if exist "searchExcel.exe" goto run
if exist "..\go.mod" if exist "..\src\cmd\server\main.go" cd /d "%~dp0.."
if exist "searchExcel.exe" goto run
if exist "build\searchExcel.exe" goto run_build
echo searchExcel.exe was not found. Extract the complete Windows ZIP package first.
pause
exit /b 1
:run
".\searchExcel.exe"
goto finished
:run_build
".\build\searchExcel.exe"
:finished
set "app_exit=%errorlevel%"
if not "%app_exit%"=="0" pause
exit /b %app_exit%
