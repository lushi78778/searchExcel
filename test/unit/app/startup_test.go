package app_test

import (
	"net"
	"strconv"
	"testing"

	"github.com/lushi78778/searchExcel/src/app"
)

func TestStartupAutomaticallySelectsAvailablePort(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	listener, err := app.ListenHTTP(strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	actual := listener.Addr().(*net.TCPAddr).Port
	if actual == 0 || actual == port {
		t.Fatalf("未避开占用端口：%d", actual)
	}
	// 返回的是已经绑定的监听器，后续服务可以直接使用，不会出现探测后被抢占。
	if duplicate, err := net.Listen("tcp", listener.Addr().String()); err == nil {
		duplicate.Close()
		t.Fatal("选出的端口未被测试实例持有")
	}
}

func TestStartupRejectsInvalidPort(t *testing.T) {
	for _, port := range []string{"invalid", "-1", "65536"} {
		if listener, err := app.ListenHTTP(port); err == nil {
			listener.Close()
			t.Fatalf("接受了无效端口：%s", port)
		}
	}
}
