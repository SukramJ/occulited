package meta

import (
	"fmt"
	"testing"
)

// bulkOf renames n objects in one revision: n object.updated events.
func bulkOf(t *testing.T, s *Store, n int, name string) uint64 {
	t.Helper()
	set := map[string]ObjectPatch{}
	for i := 0; i < n; i++ {
		v := fmt.Sprintf("%s %d", name, i)
		set[fmt.Sprintf("BidCos-RF.JEQ%07d:1", i)] = ObjectPatch{Name: &v}
	}
	rev, changed, err := s.Bulk(nil, set, nil)
	if err != nil || !changed {
		t.Fatalf("bulk of %d: %v %v", n, changed, err)
	}
	return rev
}

// drain takes what is queued until the channel is empty or closed.
func drain(ch chan Event) (events []Event, closed bool) {
	for {
		select {
		case e, ok := <-ch:
			if !ok {
				return events, true
			}
			events = append(events, e)
		default:
			return events, false
		}
	}
}

// occulited B-217: a subscriber never sees part of a revision. One without room for the whole of
// the next gets the revisions before it whole, then a resync, then a closed channel.
func TestSubscriberGetsWholeRevisionsOrResync(t *testing.T) {
	old := subscriberQueue
	subscriberQueue = 10
	defer func() { subscriberQueue = old }()
	cases := []struct {
		name   string
		bulks  []int // events per revision, written while the subscriber reads nothing
		whole  int   // revisions delivered whole
		resync bool
	}{
		{"fits", []int{3, 3, 3}, 3, false},
		{"exactly the room left but the resync's place", []int{9}, 1, false},
		{"one revision larger than the queue", []int{10}, 0, true},
		{"tail would not fit", []int{4, 4, 4}, 2, true},
		{"after the resync nothing more", []int{4, 4, 4, 1, 1}, 2, true},
		{"small ones until full", []int{3, 3, 3, 1}, 3, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _ := New(nil, nil)
			ch := s.Subscribe()
			defer s.Unsubscribe(ch)
			fast := s.Subscribe()
			defer func() { s.Unsubscribe(fast) }()
			sizes := map[uint64]int{}
			for i, n := range c.bulks {
				rev := bulkOf(t, s, n, fmt.Sprint("r", i))
				sizes[rev] = n
				got, closed := drain(fast)
				if n >= subscriberQueue {
					// larger than any queue: even a fast subscriber re-reads, and comes back
					if closed && len(got) == 1 && got[0].Kind == "resync" && got[0].Revision == rev {
						fast = s.Subscribe()
						continue
					}
					t.Fatalf("fast subscriber on an oversized revision: %+v closed %v", got, closed)
				}
				if closed || len(got) != n {
					t.Fatalf("fast subscriber: %d events, closed %v, want %d", len(got), closed, n)
				}
				for _, e := range got {
					if e.Revision != rev {
						t.Fatalf("fast subscriber: event of revision %d in %d", e.Revision, rev)
					}
				}
			}
			got, closed := drain(ch)
			per := map[uint64]int{}
			resyncs := 0
			for i, e := range got {
				if e.Kind == "resync" {
					resyncs++
					if i != len(got)-1 {
						t.Fatalf("resync not last: %+v", got)
					}
					if sizes[e.Revision] == 0 {
						t.Errorf("resync at revision %d, no such revision", e.Revision)
					}
					continue
				}
				per[e.Revision]++
			}
			for rev, n := range per {
				if n != sizes[rev] {
					t.Errorf("revision %d: %d of %d events", rev, n, sizes[rev])
				}
			}
			if len(per) != c.whole {
				t.Errorf("%d revisions whole, want %d", len(per), c.whole)
			}
			if (resyncs == 1) != c.resync || resyncs > 1 || closed != c.resync {
				t.Errorf("resyncs %d, closed %v, want resync %v", resyncs, closed, c.resync)
			}
		})
	}
}

// After a resync the subscriber is gone from the store: Unsubscribe of its channel is harmless,
// and a new subscription gets every later revision.
func TestResubscribeAfterResync(t *testing.T) {
	old := subscriberQueue
	subscriberQueue = 4
	defer func() { subscriberQueue = old }()
	s, _ := New(nil, nil)
	ch := s.Subscribe()
	bulkOf(t, s, 5, "a")
	got, closed := drain(ch)
	if len(got) != 1 || got[0].Kind != "resync" || got[0].Revision != 1 || !closed {
		t.Fatalf("got %+v closed %v", got, closed)
	}
	s.Unsubscribe(ch) // already closed by the store: no panic
	ch = s.Subscribe()
	defer s.Unsubscribe(ch)
	bulkOf(t, s, 2, "b")
	if got, closed := drain(ch); len(got) != 2 || closed || got[0].Revision != 2 {
		t.Fatalf("after resubscribe: %+v closed %v", got, closed)
	}
	if len(s.subs) != 1 {
		t.Errorf("%d subscribers, want 1", len(s.subs))
	}
}

// The replay never starts in the middle of a revision: retention drops a revision it cuts whole.
func TestRetentionKeepsWholeRevisions(t *testing.T) {
	cases := []struct {
		name      string
		bulks     []int
		first     uint64 // the oldest revision a replay can start from (since = first-1)
		remaining int
	}{
		{"under the limit", []int{400, 400}, 1, 800},
		{"cut at a boundary", []int{500, 500, 500}, 2, 1000},
		{"cut inside a revision", []int{300, 600, 300}, 2, 900},
		{"cut inside the newest", []int{300, 1200}, 3, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _ := New(nil, nil)
			for i, n := range c.bulks {
				bulkOf(t, s, n, fmt.Sprint("r", i))
			}
			if s.first != c.first || len(s.events) != c.remaining {
				t.Fatalf("first %d, %d events; want %d, %d", s.first, len(s.events), c.first, c.remaining)
			}
			if _, ok := s.EventsSince(int64(c.first) - 2); ok && c.first > 1 {
				t.Errorf("replay from before revision %d allowed", c.first)
			}
			events, ok := s.EventsSince(int64(c.first) - 1)
			if !ok || len(events) != c.remaining {
				t.Errorf("replay from %d: ok %v, %d events", c.first-1, ok, len(events))
			}
		})
	}
}
