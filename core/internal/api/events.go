// Package api implements the Unix Domain Socket HTTP/1.1 + SSE server for
// core-daemon. It binds exclusively to a 0600 UDS and never exposes TCP.
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// Event is one serialized SSE message.
type Event struct {
	Name string
	Data []byte
	Time int64
}

// Hub fans out SSE events to connected subscribers.
type Hub struct {
	mu       sync.Mutex
	subs     map[uint64]chan Event
	nextID   uint64
	closed   bool
	closedCh chan struct{}
	bufSize  int
	now      func() time.Time
}

// NewHub creates an event hub with per-subscriber buffering.
func NewHub() *Hub {
	return NewHubWithBuffer(128)
}

// NewHubWithBuffer creates a hub with a custom subscriber buffer size.
func NewHubWithBuffer(buf int) *Hub {
	if buf < 1 {
		buf = 1
	}
	return &Hub{
		subs:     map[uint64]chan Event{},
		closedCh: make(chan struct{}),
		bufSize:  buf,
		now:      time.Now,
	}
}

// Publish serializes data and fans it out to all current subscribers.
// Slow subscribers that fill their buffer drop the event rather than blocking.
func (h *Hub) Publish(event string, data any) {
	if h == nil {
		return
	}
	payload, err := json.Marshal(data)
	if err != nil {
		payload = []byte("{}")
	}
	ev := Event{Name: event, Data: payload, Time: h.now().UnixMilli()}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	for _, ch := range h.subs {
		select {
		case ch <- ev:
		default:
			// Slow consumer: drop rather than block the publisher/orchestrator.
		}
	}
	h.mu.Unlock()
}

func (h *Hub) subscribe() (uint64, chan Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		ch := make(chan Event)
		close(ch)
		return 0, ch
	}
	h.nextID++
	id := h.nextID
	ch := make(chan Event, h.bufSize)
	h.subs[id] = ch
	return id, ch
}

func (h *Hub) unsubscribe(id uint64) {
	if h == nil {
		return
	}
	h.mu.Lock()
	delete(h.subs, id)
	h.mu.Unlock()
}

// Closed reports whether the hub has been closed.
func (h *Hub) Closed() bool {
	if h == nil {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

// Close terminates all subscriber channels and prevents further publishing.
func (h *Hub) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	for id, ch := range h.subs {
		close(ch)
		delete(h.subs, id)
	}
	close(h.closedCh)
	h.mu.Unlock()
}

func (h *Hub) closedSignal() <-chan struct{} {
	if h == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return h.closedCh
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, event string, data []byte) error {
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}
