package server

import (
	"encoding/json"
	"sync"
)

// SSEMessage represents a server-sent event payload pushed to connected UI clients.
type SSEMessage struct {
	Event string `json:"event"`
	Data  string `json:"data"`
}

const globalSSETopic = "__global__"

// SSEHub fans out live document updates per doc_id and global activity events to connected browser tabs.
type SSEHub struct {
	mu   sync.RWMutex
	subs map[string]map[chan SSEMessage]struct{}
}

// NewSSEHub creates an empty SSEHub.
func NewSSEHub() *SSEHub {
	return &SSEHub{
		subs: make(map[string]map[chan SSEMessage]struct{}),
	}
}

// Subscribe registers a buffered channel for a docID and returns an unsubscribe func.
func (h *SSEHub) Subscribe(docID string) (<-chan SSEMessage, func()) {
	ch := make(chan SSEMessage, 32)
	h.mu.Lock()
	if h.subs[docID] == nil {
		h.subs[docID] = make(map[chan SSEMessage]struct{})
	}
	h.subs[docID][ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		if m, ok := h.subs[docID]; ok {
			delete(m, ch)
			if len(m) == 0 {
				delete(h.subs, docID)
			}
		}
		close(ch)
		h.mu.Unlock()
	}
}

// SubscribeGlobal registers a channel that receives global events across all docs.
func (h *SSEHub) SubscribeGlobal() (<-chan SSEMessage, func()) {
	return h.Subscribe(globalSSETopic)
}

// Publish sends an event to all subscribers of docID and also mirrors it to global listeners.
func (h *SSEHub) Publish(docID, eventName string, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	msg := SSEMessage{Event: eventName, Data: string(b)}

	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[docID] {
		select {
		case ch <- msg:
		default:
		}
	}
	if docID != globalSSETopic {
		for ch := range h.subs[globalSSETopic] {
			select {
			case ch <- msg:
			default:
			}
		}
	}
}

// PublishGlobal sends an event to all global SSE subscribers.
func (h *SSEHub) PublishGlobal(eventName string, payload any) {
	h.Publish(globalSSETopic, eventName, payload)
}
