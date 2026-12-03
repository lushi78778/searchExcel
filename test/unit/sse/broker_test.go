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
