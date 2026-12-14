package events

import (
	"testing"
	"time"
)

func TestBrokerNonBlockingWithStalledSubscriber(t *testing.T) {
	b := NewBroker()
	fastCh, unsubFast := b.Subscribe()
	defer unsubFast()

	// Stalled client never reads from its channel.
	_, unsubSlow := b.Subscribe()
	defer unsubSlow()

	if b.ClientCount() != 2 {
		t.Fatalf("expected 2 clients, got %d", b.ClientCount())
	}

	// Publish far more events than buffer capacity; must never block.
	done := make(chan struct{})
	go func() {
		for i := int64(1); i <= 100; i++ {
			b.Publish("order.updated", i)
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked on stalled subscriber")
	}

	select {
	case ev := <-fastCh:
		if ev.Type != "order.updated" || ev.EntityID != 1 {
			t.Fatalf("unexpected first event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("fast subscriber did not receive event")
	}
}
