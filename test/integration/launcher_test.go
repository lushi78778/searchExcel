package integration

import (
	"bytes"
	"os"
	"testing"
)

func TestWindowsLauncherEncoding(t *testing.T) {
	data, err := os.ReadFile("../../scripts/start.bat")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range data {
		if b > 127 {
			t.Fatal("启动器命令必须使用 ASCII，中文提示由程序输出")
		}
	}
	if !bytes.HasSuffix(data, []byte("\r\n")) || bytes.ContainsAny(bytes.ReplaceAll(data, []byte("\r\n"), nil), "\r\n") {
		t.Fatal("启动器必须使用完整 CRLF 换行")
	}
}
