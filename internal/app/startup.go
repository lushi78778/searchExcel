package app

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
)

// ListenHTTP 优先绑定指定端口；不可用时让系统原子分配空闲端口，避免先探测再绑定的竞争。
func ListenHTTP(preferred string) (net.Listener, error) {
	port, err := strconv.Atoi(preferred)
	if err != nil || port < 0 || port > 65535 {
		return nil, fmt.Errorf("端口设置无效：%s", preferred)
	}
	// 原生程序与实际打开的本机地址一致；避免通配 IPv6 监听与已有 IPv4
	// 本机服务共用端口，导致浏览器访问到另一个实例。容器仍供映射端口访问。
	host := "127.0.0.1"
	if inContainer() {
		host = "0.0.0.0"
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil && port != 0 {
		return net.Listen("tcp4", net.JoinHostPort(host, "0"))
	}
	return listener, err
}

func inContainer() bool {
	_, err := os.Stat("/.dockerenv")
	return err == nil
}

func shouldOpenBrowser() bool {
	if inContainer() || os.Getenv("CI") != "" || os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	return runtime.GOOS == "windows" || runtime.GOOS == "darwin" || os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func openBrowser(ctx context.Context, url string) error {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.CommandContext(ctx, "open", url)
	case "windows":
		command = exec.CommandContext(ctx, "rundll32.exe", "url.dll,FileProtocolHandler", url)
	default:
		command = exec.CommandContext(ctx, "xdg-open", url)
	}
	return command.Run()
}
