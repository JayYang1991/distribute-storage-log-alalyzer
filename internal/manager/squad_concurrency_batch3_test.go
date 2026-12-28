package manager

import (
	"testing"
	"time"
)

func TestControlStreamBroadcastCoalescingAndTargetedDelivery(t *testing.T) {
	s, _ := diagnosisServer(t)
	ch1, unsub1 := s.subscribeRuntimeControl("rt-1")
	defer unsub1()
	ch2, unsub2 := s.subscribeRuntimeControl("rt-2")
	defer unsub2()

	// Burst 10 full-fleet broadcasts within a few milliseconds.
	for i := 0; i < 10; i++ {
		s.broadcastTaskAvailableToRuntimes(nil)
	}
	// Wait past the 100ms coalesce window to collect the trailing edge.
	time.Sleep(180 * time.Millisecond)

	count1 := 0
	for {
		select {
		case <-ch1:
			count1++
		default:
			goto doneDrain1
		}
	}
doneDrain1:
	if count1 < 1 || count1 > 3 {
		t.Fatalf("expected 10 burst broadcasts coalesced into 1..3 events, got %d", count1)
	}

	// Drain ch2 too.
	for len(ch2) > 0 {
		<-ch2
	}

	// Targeted broadcast must deliver immediately only to target runtime.
	s.broadcastTaskAvailableToRuntimes([]string{"rt-2"})
	select {
	case ev := <-ch2:
		if ev.Type != "task.available" || ev.RuntimeID != "rt-2" {
			t.Fatalf("unexpected targeted event: %+v", ev)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("targeted broadcast was delayed or dropped")
	}
	select {
	case ev := <-ch1:
		t.Fatalf("non-target runtime received targeted broadcast: %+v", ev)
	default:
	}
}
