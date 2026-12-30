package service

import (
	"encoding/json"
	"sync"
	"time"
)

// Hub is an in-process SSE broker. In the full architecture this maps to
// PostgreSQL LISTEN/NOTIFY; the frontend contract is identical.
type Hub struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
	seq     int64
}

func NewHub() *Hub {
	return &Hub{clients: make(map[chan []byte]struct{})}
}

func (h *Hub) Subscribe() chan []byte {
	ch := make(chan []byte, 64)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *Hub) Unsubscribe(ch chan []byte) {
	h.mu.Lock()
	if _, ok := h.clients[ch]; ok {
		delete(h.clients, ch)
		close(ch)
	}
	h.mu.Unlock()
}

func (h *Hub) Publish(eventType string, data any) {
	h.mu.Lock()
	h.seq++
	env := map[string]any{
		"id":   h.seq,
		"type": eventType,
		"ts":   time.Now().UTC().Format(time.RFC3339Nano),
		"data": data,
	}
	b, err := json.Marshal(env)
	if err == nil {
		for ch := range h.clients {
			select {
			case ch <- b:
			default:
				// slow consumer: drop; client resyncs on reconnect
			}
		}
	}
	h.mu.Unlock()
}
