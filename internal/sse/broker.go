// internal/sse/broker.go
package sse

import (
	"encoding/json"
	"log"
	"sync"
)

// ProgressUpdate 定義了我們向前端推送的進度訊息格式
type ProgressUpdate struct {
	Step      string `json:"step"`
	Filename  string `json:"filename"`
	Processed int    `json:"processed"`
	Total     int    `json:"total"`
	Level     string `json:"level"`
	Message   string `json:"message"`
}

// Broker 結構體管理所有 SSE 客戶端和訊息廣播
type Broker struct {
	clients        map[chan string]bool
	mu             sync.Mutex
	Notifier       chan []byte
	newClients     chan chan string
	closingClients chan chan string
}

var mainBroker *Broker

func init() {
	mainBroker = &Broker{
		clients:        make(map[chan string]bool),
		Notifier:       make(chan []byte, 1),
		newClients:     make(chan chan string),
		closingClients: make(chan chan string),
	}
}

// GetBroker 返回全域的 Broker 實例
func GetBroker() *Broker {
	return mainBroker
}

// Start 啟動 Broker 的監聽迴圈
func (b *Broker) Start() {
	go func() {
		for {
			select {
			case s := <-b.newClients:
				b.mu.Lock()
				b.clients[s] = true
				log.Println("SSE client added. Total clients:", len(b.clients))
				b.mu.Unlock()
			case s := <-b.closingClients:
				b.mu.Lock()
				delete(b.clients, s)
				log.Println("SSE client removed. Total clients:", len(b.clients))
				b.mu.Unlock()
			case event := <-b.Notifier:
				b.mu.Lock()
				for clientMessageChan := range b.clients {
					select {
					case clientMessageChan <- string(event):
					default:
					}
				}
				b.mu.Unlock()
			}
		}
	}()
}

// AddClient 用於註冊新的客戶端
func (b *Broker) AddClient(clientChan chan string) {
	b.newClients <- clientChan
}

// RemoveClient 用於移除客戶端
func (b *Broker) RemoveClient(clientChan chan string) {
	b.closingClients <- clientChan
}

// Notify 將進度更新廣播給所有客戶端
func (b *Broker) Notify(update ProgressUpdate) {
	jsonData, err := json.Marshal(update)
	if err != nil {
		log.Printf("SSE notify error - failed to marshal json: %v", err)
		return
	}
	b.Notifier <- jsonData
}

// Log 是一個方便的方法，用於發送純日誌訊息
func (b *Broker) Log(level, message string) {
	// 這裡對 Notify 的呼叫，在 Notify 的定義修正後，也會自動變為合法
	b.Notify(ProgressUpdate{Level: level, Message: message})
}
