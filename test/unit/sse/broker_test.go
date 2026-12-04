package sse_test

import (
	"testing"
	"time"

	"github.com/lushi78778/searchExcel/src/sse"
)

func TestProgressWithoutClientsAndReconnect(t *testing.T) {
	b := sse.NewBroker()
	if !b.TryStart("开始") || b.TryStart("重复") {
		t.Fatal("busy guard failed")
	}
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			b.Notify(sse.ProgressUpdate{Step: "indexing", Processed: i, Total: 100})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("progress blocked without clients")
	}
	b.Notify(sse.ProgressUpdate{Step: "finished", Message: "完成"})
	if b.Snapshot().Running {
		t.Fatal("task still running")
	}
	c := make(chan string, 1)
	b.AddClient(c)
	defer b.RemoveClient(c)
	select {
	case <-c:
	default:
		t.Fatal("reconnect lost snapshot")
	}
	if !b.TryStart("下一个") {
		t.Fatal("cannot start next task")
	}
}

func TestBrokerMonotonicSequenceAndLogRetention(t *testing.T) {
	b := sse.NewBroker()
	if !b.TryStart("准备导入") {
		t.Fatal("TryStart failed")
	}
	prev := b.Snapshot().Updated
	for i := 0; i < 200; i++ {
		b.Log("warning", "已跳过文件-"+time.Duration(i).String())
		cur := b.Snapshot().Updated
		if cur <= prev {
			t.Fatalf("非单调递增版本号：%d <= %d", cur, prev)
		}
		prev = cur
	}
	b.Notify(sse.ProgressUpdate{Step: "finished", Level: "warning", Message: "处理完成：跳过 200 个文件"})
	if b.Snapshot().Updated <= prev {
		t.Fatal("完成状态版本号未递增")
	}
	logs := b.Logs()
	if len(logs) != 150 {
		t.Fatalf("日志环形缓冲长度异常：%d", len(logs))
	}
	if logs[len(logs)-1].Message != "处理完成：跳过 200 个文件" {
		t.Fatalf("最新完成日志缺失：%+v", logs[len(logs)-1])
	}
	for i := 1; i < len(logs); i++ {
		if logs[i].Seq <= logs[i-1].Seq {
			t.Fatalf("日志序号未严格递增：%d <= %d", logs[i].Seq, logs[i-1].Seq)
		}
	}
}

func TestTransientProgressDoesNotEvictSkippedFileWarnings(t *testing.T) {
	b := sse.NewBroker()
	b.TryStart("开始导入")
	b.Log("warning", "已跳过「坏表.xls」：缺少 Workbook 数据流")
	for i := 1; i <= 500; i++ {
		b.Notify(sse.ProgressUpdate{
			Step:      "indexing",
			Processed: i,
			Total:     500,
			Message:   "正在整理文件",
		})
	}
	b.Notify(sse.ProgressUpdate{Step: "finished", Level: "warning", Message: "处理完成：成功 500 个，跳过 1 个"})
	logs := b.Logs()
	if len(logs) != 3 || logs[1].Message != "已跳过「坏表.xls」：缺少 Workbook 数据流" {
		t.Fatalf("高频进度冲刷掉了跳过警告：%+v", logs)
	}
}
