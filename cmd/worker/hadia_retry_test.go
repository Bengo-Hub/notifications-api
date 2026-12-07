package main

import (
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// A failed Hadia event is redelivered after a growing, jittered delay, never at once.
func TestNakHadiaSpacesRetries(t *testing.T) {
	prev := time.Duration(0)
	for n := uint64(1); n <= 2; n++ {
		m := &fakeRetryMsg{delivered: n}
		nakHadia(m, zap.NewNop(), "reservation.created")
		if !m.naked || m.acked {
			t.Fatalf("delivery %d: want a delayed nak, got naked=%v acked=%v", n, m.naked, m.acked)
		}
		if m.nakDelay < hadiaRetryBase || m.nakDelay > hadiaRetryCap+time.Second {
			t.Fatalf("delivery %d: delay %v outside [%v, %v]", n, m.nakDelay, hadiaRetryBase, hadiaRetryCap+time.Second)
		}
		if m.nakDelay <= prev-time.Second {
			t.Fatalf("delivery %d: delay %v did not grow from %v", n, m.nakDelay, prev)
		}
		prev = m.nakDelay
	}
}

// The last delivery logs the give-up loudly; the server then stops at MaxDeliver.
func TestNakHadiaLogsGiveUpOnLastDelivery(t *testing.T) {
	core, logs := observer.New(zap.ErrorLevel)
	m := &fakeRetryMsg{delivered: hadiaMaxDeliver}
	nakHadia(m, zap.New(core), "reservation.moved")
	if logs.FilterMessageSnippet("gave up").Len() != 1 {
		t.Fatalf("want one gave-up error line, got %d", logs.Len())
	}
}

// The delay never passes the cap, however many deliveries.
func TestHadiaRetryDelayCapped(t *testing.T) {
	if d := hadiaRetryDelay(40); d > hadiaRetryCap+time.Second {
		t.Fatalf("delay %v passed the cap", d)
	}
}
