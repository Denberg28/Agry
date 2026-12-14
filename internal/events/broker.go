package events

import (
	"encoding/json"
	"sync"
	"time"
)

// Events — Bounded SSE broadcast policy
// Each connected LAN/local station receives a buffered channel of Event messages.
// Slow or stalled clients drop buffered updates rather than blocking POS writes.
const defaultClientBuffer = 32

// Event is a typed live notification sent over Server-Sent Events (/api/v1/events).
type Event struct {
	Type      string `json:"type"`
	EntityID  int64  `json:"entity_id,omitempty"`
	Timestamp string `json:"timestamp"`
}

// Broker manages live station subscribers without external message brokers.
type Broker struct {
	mu      sync.RWMutex
	clients map[chan Event]struct{}
}

// NewBroker constructs an empty SSE broadcast hub.
func NewBroker() *Broker {
	return &Broker{
		clients: make(map[chan Event]struct{}),
	}
}

// Subscribe registers a station stream and returns its channel plus an unsubscribe cleanup.
func (b *Broker) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, defaultClientBuffer)
	b.mu.Lock()
	b.clients[ch] = struct{}{}
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		if _, ok := b.clients[ch]; ok {
			delete(b.clients, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// Publish fans out an event non-blockingly to every active station subscriber.
func (b *Broker) Publish(eventType string, entityID int64) {
	ev := Event{
		Type:      eventType,
		EntityID:  entityID,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.clients {
		select {
		case ch <- ev:
		default:
			// Drop for stalled subscriber; client reconciles on next refresh/reconnect.
		}
	}
}

// ClientCount reports the number of connected live SSE displays/stations.
func (b *Broker) ClientCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients)
}

// EncodeJSON serializes an Event for the SSE data line.
func (e Event) EncodeJSON() []byte {
	raw, _ := json.Marshal(e)
	return raw
}
