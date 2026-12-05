package rpcsub

import (
	"sync"
	"testing"
	"time"
)

type countingHandler struct {
	mu     sync.Mutex
	events []string
}

func (c *countingHandler) Event(e Event) {
	c.mu.Lock()
	c.events = append(c.events, e.Key)
	c.mu.Unlock()
}
func (c *countingHandler) Interface(string, string, time.Time) {}
func (c *countingHandler) Devices(string, string, []string)    {}

// occulited task 224: a message for the clients alone reaches the ring and the raw readers (the
// remote streams), but neither the enrich hook - the state store - nor an attached handler.
func TestAMessageForTheClientsAlone(t *testing.T) {
	enriched := 0
	s := New(Config{Listen: "127.0.0.1:0", Enrich: func(*Message, time.Time) { enriched++ }})
	h := &countingHandler{}
	s.Attach(h)
	ch, _, stop := s.Messages()
	defer stop()
	s.Publish(Message{Type: "event", Interface: "BidCos-RF", Address: "A:0", Key: "UNREACH", Value: false, ClientsOnly: true})
	s.Publish(Message{Type: "event", Interface: "BidCos-RF", Address: "A:0", Key: "LOWBAT", Value: true})
	first, second := <-ch, <-ch
	if first.Key != "UNREACH" || !first.ClientsOnly || second.Key != "LOWBAT" || first.Seq+1 != second.Seq {
		t.Fatalf("the readers: %+v %+v", first, second)
	}
	if msgs, ok := s.Replay(0); !ok || len(msgs) != 2 {
		t.Fatalf("the ring: %v %v", msgs, ok)
	}
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		got := append([]string{}, h.events...)
		h.mu.Unlock()
		if len(got) == 1 && got[0] == "LOWBAT" {
			break
		}
		if len(got) > 1 || time.Now().After(end) {
			t.Fatalf("the handler got %v", got)
		}
	}
	if enriched != 1 {
		t.Fatalf("enriched %d messages, want 1", enriched)
	}
}
