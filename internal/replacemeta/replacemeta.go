// Package replacemeta moves the metadata of a replaced device to its successor (occulited task
// 226). An interface process's replaceDevice(old, new) reaches occulited's bus as a devices
// message with op replaced; on a CCU, ReGa keeps the device's object and swaps its address, so
// names, rooms and programs stay. Here the metadata store keys an object by its address, so the
// objects move: the device's object to the new address, each channel's to the new device's
// channel of the same number where the new device has one (a channel it lacks keeps its object
// at the old address, orphaned, as before). Every namespace goes along; the suppression rules
// (namespace servicemessages, on the device's object) lose the entries whose datapoint the new
// device lacks. When the new address already has an object, the moved one wins (meta.MoveObjects).
//
// The move needs the new device's description (its channels, their VALUES). When the interface
// process cannot give it yet, the move waits: it is tried again on the interface's up or restart,
// on a newDevices or readdedDevice of the new address and on a timer, until the schedule ends.
// What waits is kept in memory only - after a restart of occulited the old objects stay where
// they are, orphaned, as they did before this package, and nothing is lost. A move that arrives
// twice finds no old object the second time and changes nothing.
package replacemeta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hobbyquaker/occulited/internal/meta"
	"github.com/hobbyquaker/occulited/internal/paramsets"
	"github.com/hobbyquaker/occulited/internal/rpcsub"
)

// Namespace is the suppression rules' namespace (docs/meta-format.md; package svcmask).
const Namespace = "servicemessages"

// Store is the metadata store as the move needs it.
type Store interface {
	Snapshot() *meta.Document
	MoveObjects(ifMatch *uint64, moves []meta.Move) (uint64, bool, error)
}

// Devices are the interface processes' descriptions (the paramset cache).
type Devices interface {
	Device(ctx context.Context, iface, address string) (paramsets.Device, error)
	Describe(ctx context.Context, iface, address, paramset string) (string, paramsets.Description, error)
}

// DefaultRetry is when a move that could not be planned is tried again, after the last failure.
var DefaultRetry = []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute}

// errPermanent marks a replacement no retry can move (the new address is a channel's).
var errPermanent = errors.New("not movable")

// Service is the bus handler. Attach it with rpcsub.Subscriber.Attach.
type Service struct {
	Store        Store
	Descriptions Devices
	Log          *slog.Logger
	// Ctx bounds the attempts (the daemon's); nil = Background. Timeout bounds one; 0 = 30 s.
	Ctx     context.Context
	Timeout time.Duration
	// Retry is the schedule after a failed attempt; nil = DefaultRetry. AfterFunc is the clock.
	Retry     []time.Duration
	AfterFunc func(d time.Duration, f func()) *time.Timer
	// Done, when set, is told after every attempt (tests): the result, nil once moved or nothing to move.
	Done func(iface, old, new string, err error)

	run     sync.Mutex // one attempt at a time: the moves are read from one snapshot each
	mu      sync.Mutex
	pending map[string]*job // iface + "/" + old
}

type job struct {
	iface, old, new string
	tries           int
	timer           *time.Timer
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Event is the bus's datapoint change: nothing to move.
func (s *Service) Event(rpcsub.Event) {}

// Interface tries the waiting moves of an interface that came up or restarted.
func (s *Service) Interface(name, state string, _ time.Time) {
	if state != "up" && state != "restarted" {
		return
	}
	s.retry(func(j *job) bool { return j.iface == name })
}

// Devices starts a move on replaced, and tries a waiting one again when its new device is
// announced (newDevices, readdedDevice).
func (s *Service) Devices(iface, op string, addresses []string) {
	switch op {
	case "replaced":
		if len(addresses) != 2 || addresses[0] == "" || addresses[1] == "" || addresses[0] == addresses[1] {
			return
		}
		j := &job{iface: iface, old: addresses[0], new: addresses[1]}
		s.mu.Lock()
		if s.pending == nil {
			s.pending = map[string]*job{}
		}
		if prev := s.pending[iface+"/"+j.old]; prev != nil && prev.timer != nil {
			prev.timer.Stop()
		}
		s.pending[iface+"/"+j.old] = j
		s.mu.Unlock()
		go s.attempt(j)
	case "new", "readded":
		s.retry(func(j *job) bool {
			if j.iface != iface {
				return false
			}
			for _, a := range addresses {
				if a == j.new || strings.HasPrefix(a, j.new+":") {
					return true
				}
			}
			return false
		})
	}
}

// retry starts an attempt now for every waiting move that match picks.
func (s *Service) retry(match func(*job) bool) {
	s.mu.Lock()
	var due []*job
	for _, j := range s.pending {
		if match(j) {
			if j.timer != nil {
				j.timer.Stop()
				j.timer = nil
			}
			due = append(due, j)
		}
	}
	s.mu.Unlock()
	for _, j := range due {
		go s.attempt(j)
	}
}

func (s *Service) ctx() (context.Context, context.CancelFunc) {
	ctx := s.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	t := s.Timeout
	if t == 0 {
		t = 30 * time.Second
	}
	return context.WithTimeout(ctx, t)
}

// attempt plans and applies one move; a failure waits for the next try.
func (s *Service) attempt(j *job) {
	s.run.Lock()
	s.mu.Lock()
	current := s.pending[j.iface+"/"+j.old] == j
	s.mu.Unlock()
	if !current { // done by an earlier attempt, or replaced by a newer replacement of the same device
		s.run.Unlock()
		return
	}
	ctx, cancel := s.ctx()
	err := s.move(ctx, j.iface, j.old, j.new)
	cancel()
	s.run.Unlock()

	s.mu.Lock()
	if s.pending[j.iface+"/"+j.old] == j {
		retry := s.Retry
		if retry == nil {
			retry = DefaultRetry
		}
		switch {
		case err == nil || errors.Is(err, errPermanent):
			delete(s.pending, j.iface+"/"+j.old)
		case j.tries >= len(retry):
			delete(s.pending, j.iface+"/"+j.old)
			s.log().Warn("replaced device: the metadata stays at the old address, the new device could not be read", "interface", j.iface, "old", j.old, "new", j.new, "tries", j.tries+1, "err", err)
		default:
			after := s.AfterFunc
			if after == nil {
				after = time.AfterFunc
			}
			d := retry[j.tries]
			j.tries++
			if j.timer != nil {
				j.timer.Stop() // a second attempt that ran while a timer waited
			}
			j.timer = after(d, func() {
				s.mu.Lock()
				j.timer = nil
				s.mu.Unlock()
				s.attempt(j)
			})
			s.log().Info("replaced device: the metadata waits for the new device's description", "interface", j.iface, "old", j.old, "new", j.new, "retry_in", d.String(), "err", err)
		}
	}
	s.mu.Unlock()
	if s.Done != nil {
		s.Done(j.iface, j.old, j.new, err)
	}
}

// move moves the old device's objects in one revision; nil when there was nothing to move.
func (s *Service) move(ctx context.Context, iface, old, nw string) error {
	doc := s.Store.Snapshot()
	oldDev := iface + "." + old
	var refs []string
	for ref := range doc.Objects {
		if ref == oldDev || strings.HasPrefix(ref, oldDev+":") {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return nil // nothing named, or moved already
	}
	sort.Strings(refs)
	dev, err := s.Descriptions.Device(ctx, iface, nw)
	if err != nil {
		return fmt.Errorf("the new device %s: %w", nw, err)
	}
	if dev.Parent != "" || strings.Contains(nw, ":") {
		s.log().Warn("replaced device: the new address is a channel's; nothing moved", "interface", iface, "old", old, "new", nw)
		return fmt.Errorf("%s is a channel: %w", nw, errPermanent)
	}
	channels := map[string]bool{}
	for _, c := range dev.Children {
		channels[c] = true
	}
	var moves []meta.Move
	kept, dropped := 0, 0
	for _, ref := range refs {
		addr := ref[len(iface)+1:]
		to := nw + addr[len(old):] // the device, or the channel of the same number
		if addr != old && !channels[to] {
			kept++
			continue
		}
		m := meta.Move{From: ref, To: iface + "." + to}
		if addr == old {
			if raw, ok := doc.Objects[ref].Meta[Namespace]; ok {
				rules, n, err := s.rules(ctx, iface, nw, channels, raw)
				if err != nil {
					return err
				}
				if n > 0 {
					m.Meta = map[string]json.RawMessage{Namespace: rules}
					dropped = n
				}
			}
		}
		moves = append(moves, m)
	}
	rev, changed, err := s.Store.MoveObjects(nil, moves)
	if err != nil {
		return err
	}
	if changed {
		s.log().Info("replaced device: metadata moved to the new device", "interface", iface, "old", old, "new", nw, "objects", len(moves), "kept_at_old", kept, "rules_dropped", dropped, "revision", rev)
	}
	return nil
}

// rules is the suppression rules without the entries the new device has no datapoint for, and how
// many it dropped (0: the value goes along as it is). A value of another shape is no rule
// (docs/meta-format.md) and goes along untouched; keys beside the two lists are kept.
func (s *Service) rules(ctx context.Context, iface, nw string, channels map[string]bool, raw json.RawMessage) (json.RawMessage, int, error) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, 0, nil
	}
	values := map[string]paramsets.Description{}
	has := func(ch, dp string) (bool, error) {
		addr := nw + ":" + ch
		if !channels[addr] {
			return false, nil
		}
		d, ok := values[ch]
		if !ok {
			cd, err := s.Descriptions.Device(ctx, iface, addr)
			if err != nil {
				return false, fmt.Errorf("the new channel %s: %w", addr, err)
			}
			if contains(cd.Paramsets, "VALUES") {
				if _, d, err = s.Descriptions.Describe(ctx, iface, addr, "VALUES"); err != nil {
					return false, fmt.Errorf("the new channel %s's datapoints: %w", addr, err)
				}
			}
			values[ch] = d
		}
		_, a := d[dp]
		_, b := d["STICKY_"+dp]
		return a || b, nil
	}
	dropped := 0
	for _, key := range []string{"suppressed", "until_clear"} {
		v, ok := m[key]
		if !ok {
			continue
		}
		var list []string
		if json.Unmarshal(v, &list) != nil {
			return nil, 0, nil
		}
		var out []string
		for _, e := range list {
			keep := true
			if ch, dp, ok := strings.Cut(e, ":"); ok && e != "*" {
				var err error
				if keep, err = has(ch, dp); err != nil {
					return nil, 0, err
				}
			}
			if keep {
				out = append(out, e)
			} else {
				dropped++
			}
		}
		if len(out) == 0 {
			delete(m, key)
		} else {
			m[key], _ = json.Marshal(out)
		}
	}
	if dropped == 0 {
		return nil, 0, nil
	}
	if len(m) == 0 {
		return nil, dropped, nil // the namespace goes
	}
	b, _ := json.Marshal(m)
	return b, dropped, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
