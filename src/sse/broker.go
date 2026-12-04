package sse

import (
	"encoding/json"
	"sync"
	"time"
)

type ProgressUpdate struct {
	Step      string `json:"step"`
	Filename  string `json:"filename"`
	Processed int    `json:"processed"`
	Total     int    `json:"total"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Running   bool   `json:"running"`
	Updated   int64  `json:"updated"`
}

type LogEntry struct {
	Seq     int64  `json:"seq"`
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

const maxBrokerLogs = 150

type Broker struct {
	mu      sync.Mutex
	clients map[chan string]bool
	current ProgressUpdate
	seq     int64
	logs    []LogEntry
}

func NewBroker() *Broker { return &Broker{clients: make(map[chan string]bool)} }

var mainBroker = NewBroker()

func GetBroker() *Broker                   { return mainBroker }
func (b *Broker) Start()                   {}
func (b *Broker) Snapshot() ProgressUpdate { b.mu.Lock(); defer b.mu.Unlock(); return b.current }
func (b *Broker) Logs() []LogEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]LogEntry(nil), b.logs...)
}

// TryStart 在同一把锁下检查并占用任务槽，防止多个请求同时开始整理。
func (b *Broker) TryStart(message string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current.Running {
		return false
	}
	b.publishLocked(ProgressUpdate{Step: "preparing", Message: message, Running: true})
	return true
}
func (b *Broker) AddClient(c chan string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.clients[c] = true
	data, _ := json.Marshal(b.current)
	select {
	case c <- string(data):
	default:
	}
}
func (b *Broker) RemoveClient(c chan string) { b.mu.Lock(); defer b.mu.Unlock(); delete(b.clients, c) }
func (b *Broker) publishLocked(u ProgressUpdate) {
	now := time.Now()
	seq := now.UnixMilli()
	if seq <= b.seq {
		seq = b.seq + 1
	}
	b.seq = seq
	u.Updated = seq
	b.current = u
	if shouldRecordLog(u) && (len(b.logs) == 0 || b.logs[len(b.logs)-1].Message != u.Message) {
		level := u.Level
		if u.Step == "error" {
			level = "error"
		}
		b.logs = append(b.logs, LogEntry{
			Seq:     seq,
			Time:    now.Format("15:04:05"),
			Level:   level,
			Message: u.Message,
		})
		if len(b.logs) > maxBrokerLogs {
			b.logs = append([]LogEntry(nil), b.logs[len(b.logs)-maxBrokerLogs:]...)
		}
	}
	data, _ := json.Marshal(u)
	for c := range b.clients {
		select {
		case c <- string(data):
		default:
		}
	}
}
func shouldRecordLog(u ProgressUpdate) bool {
	if u.Message == "" {
		return false
	}
	if u.Level != "" {
		return true
	}
	return u.Step == "preparing" || u.Step == "finished" || u.Step == "error"
}

func (b *Broker) Notify(u ProgressUpdate) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u.Running = b.current.Running && u.Step != "finished" && u.Step != "error"
	b.publishLocked(u)
}
func (b *Broker) Log(level, message string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u := b.current
	u.Level = level
	u.Message = message
	b.publishLocked(u)
}
