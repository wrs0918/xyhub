package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// SSEEvent represents a single Server-Sent Event frame.
type SSEEvent struct {
	Type string
	Data []byte
}

// SSEHub manages live Server-Sent Event subscribers with non-blocking fan-out.
type SSEHub struct {
	mu      sync.RWMutex
	clients map[chan SSEEvent]struct{}
}

// NewSSEHub constructs an initialized SSEHub.
func NewSSEHub() *SSEHub {
	return &SSEHub{
		clients: make(map[chan SSEEvent]struct{}),
	}
}

// Subscribe registers a new subscriber channel and returns an unsubscribe cleanup function.
func (h *SSEHub) Subscribe() (chan SSEEvent, func()) {
	ch := make(chan SSEEvent, 64)
	h.mu.Lock()
	if h.clients == nil {
		h.clients = make(map[chan SSEEvent]struct{})
	}
	h.clients[ch] = struct{}{}
	h.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.clients, ch)
			h.mu.Unlock()
		})
	}
	return ch, unsub
}

// Publish serializes payload as JSON and fans it out to all connected subscribers without blocking.
func (h *SSEHub) Publish(eventType string, payload any) {
	if h == nil {
		return
	}
	evType := strings.TrimSpace(eventType)
	if evType == "" {
		evType = "message"
	}
	data, err := json.Marshal(payload)
	if err != nil {
		data = []byte("{}")
	}
	ev := SSEEvent{
		Type: evType,
		Data: data,
	}

	h.mu.RLock()
	for ch := range h.clients {
		select {
		case ch <- ev:
		default:
			// Drop if subscriber is too slow so live traffic never stalls.
		}
	}
	h.mu.RUnlock()
}

// SubscriberCount returns the number of active SSE subscribers.
func (h *SSEHub) SubscriberCount() int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// EmitEvent invalidates cached read snapshots and broadcasts an SSE event to all connected dashboard clients.
func (s *Server) EmitEvent(eventType string, payload any) {
	if s == nil {
		return
	}
	s.invalidateReadCache()
	if s.sseHub == nil {
		return
	}
	s.sseHub.Publish(eventType, payload)
}

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	rc := http.NewResponseController(w)
	flusher, hasFlusher := w.(http.Flusher)
	flush := func() {
		if rc != nil {
			if err := rc.Flush(); err == nil {
				return
			}
		}
		if hasFlusher {
			flusher.Flush()
		}
	}

	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, ": connected\n\nevent: connected\ndata: {\"ok\":true}\n\n")
	flush()

	if s.sseHub == nil {
		<-r.Context().Done()
		return
	}

	ch, unsub := s.sseHub.Subscribe()
	defer unsub()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, ev.Data)
			flush()
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flush()
		}
	}
}
