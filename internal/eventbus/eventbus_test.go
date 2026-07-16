package eventbus_test

import (
	"testing"
	"time"

	"github.com/SbxTheDead/armada/internal/eventbus"
)

func TestHub_PublishReachesSubscriber(t *testing.T) {
	h := eventbus.New()
	ch, unsub := h.Subscribe("t1", "sys1")
	defer unsub()

	h.NotifyTask("t1", "sys1")
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("subscriber did not receive the wake")
	}
}

func TestHub_IsolatesSystems(t *testing.T) {
	h := eventbus.New()
	ch, unsub := h.Subscribe("t1", "sys1")
	defer unsub()

	// A wake for a different system must not reach this subscriber.
	h.NotifyTask("t1", "other")
	select {
	case <-ch:
		t.Fatal("received a wake meant for another system")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestHub_UnsubscribeStopsDelivery(t *testing.T) {
	h := eventbus.New()
	ch, unsub := h.Subscribe("t1", "sys1")
	unsub()

	h.NotifyTask("t1", "sys1")
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("received a wake after unsubscribe")
		}
	case <-time.After(50 * time.Millisecond):
	}
}
