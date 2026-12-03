package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 在真正的 cmd.exe 中执行交付的启动器，覆盖中文、空格、括号和感叹号目录。
func TestWindowsLauncherRunsNativeProgram(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "helper.go")
	if err := os.WriteFile(source, []byte(`package main
import "os"
func main(){ cwd,err:=os.Getwd(); if err!=nil {os.Exit(9)}; if os.WriteFile(os.Getenv("STARTUP_RECEIPT"),[]byte(cwd),0600)!=nil {os.Exit(9)}; if os.Getenv("STARTUP_FAIL")=="1" {os.Exit(7)} }
`), 0644); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "helper.exe")
	if output, err := exec.Command("go", "build", "-o", binary, source).CombinedOutput(); err != nil {
		t.Fatalf("编译测试程序：%v %s", err, output)
	}
	program, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := os.ReadFile("../../scripts/start.bat")
	if err != nil {
		t.Fatal(err)
	}
	for _, layout := range []string{"package", "source", "build"} {
		t.Run(layout, func(t *testing.T) {
			home := filepath.Join(root, layout, "中文 空格 (目录)!")
			scriptDir, exeDir := home, home
			if layout != "package" {
				scriptDir = filepath.Join(home, "scripts")
				if err := os.MkdirAll(filepath.Join(home, "src", "cmd", "server"), 0755); err != nil {
					t.Fatal(err)
				}
				for _, file := range []string{"go.mod", filepath.Join("src", "cmd", "server", "main.go")} {
					if err := os.WriteFile(filepath.Join(home, file), nil, 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if layout == "build" {
				exeDir = filepath.Join(home, "build")
			}
			for _, dir := range []string{scriptDir, exeDir} {
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(exeDir, "searchExcel.exe"), program, 0755); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(scriptDir, "start.bat")
			if err := os.WriteFile(script, launcher, 0644); err != nil {
				t.Fatal(err)
			}
			for _, fail := range []bool{false, true} {
				receipt := filepath.Join(home, "cwd.txt")
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, "cmd.exe")
				// cmd 的引用规则不同于普通 Windows 程序，显式保留 /c 外层引号。
				cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /c ""` + script + `""`}
				cmd.Dir = root
				cmd.Env = append(os.Environ(), "STARTUP_RECEIPT="+receipt, "STARTUP_FAIL=0")
				if fail {
					cmd.Env = append(cmd.Env, "STARTUP_FAIL=1")
				}
				cmd.Stdin = strings.NewReader("\r\n")
				output, err := cmd.CombinedOutput()
				if (!fail && err != nil) || (fail && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 7)) {
					t.Fatalf("启动失败 fail=%t：%v %s", fail, err, output)
				}
				cwd, err := os.ReadFile(receipt)
				if err != nil || !strings.EqualFold(filepath.Clean(string(cwd)), filepath.Clean(home)) {
					t.Fatalf("工作目录错误：%q %v", cwd, err)
				}
			}
		})
	}
}
