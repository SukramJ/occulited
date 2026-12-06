package replacemeta

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/hobbyquaker/occulited/internal/meta"
	"github.com/hobbyquaker/occulited/internal/paramsets"
	"github.com/hobbyquaker/occulited/internal/rpcsub"
)

// fakeDevices is the interface process as the paramset cache answers for it.
type fakeDevices struct {
	mu      sync.Mutex
	devices map[string]paramsets.Device
	values  map[string]paramsets.Description
	fail    error // every call fails while set
	failVal error // the VALUES descriptions fail while set
	calls   int
}

func (f *fakeDevices) Device(_ context.Context, iface, address string) (paramsets.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.fail != nil {
		return paramsets.Device{}, f.fail
	}
	d, ok := f.devices[iface+"/"+address]
	if !ok {
		return paramsets.Device{}, errors.New("unknown device")
	}
	return d, nil
}

func (f *fakeDevices) Describe(_ context.Context, iface, address, paramset string) (string, paramsets.Description, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failVal != nil {
		return "", nil, f.failVal
	}
	return "k", f.values[iface+"/"+address+"/"+paramset], nil
}

func (f *fakeDevices) set(fail error) {
	f.mu.Lock()
	f.fail = fail
	f.mu.Unlock()
}

// newDevices describes the new thermostat NEW: channels 0 and 1 (no 2), 0 with LOWBAT and
// STICKY_UNREACH, 1 without a service datapoint, 3 without a VALUES paramset.
func newDevices() *fakeDevices {
	return &fakeDevices{
		devices: map[string]paramsets.Device{
			"BidCos-RF/NEW":   {Address: "NEW", Type: "HM-CC-RT-DN", Children: []string{"NEW:0", "NEW:1", "NEW:3"}},
			"BidCos-RF/NEW:0": {Address: "NEW:0", Parent: "NEW", Paramsets: []string{"MASTER", "VALUES"}},
			"BidCos-RF/NEW:1": {Address: "NEW:1", Parent: "NEW", Paramsets: []string{"MASTER", "VALUES"}},
			"BidCos-RF/NEW:3": {Address: "NEW:3", Parent: "NEW", Paramsets: []string{"MASTER"}},
			"BidCos-RF/NEW:9": {Address: "NEW:9", Parent: "NEW"},
		},
		values: map[string]paramsets.Description{
			"BidCos-RF/NEW:0/VALUES": {"LOWBAT": map[string]any{"TYPE": "BOOL"}, "STICKY_UNREACH": map[string]any{"TYPE": "BOOL"}},
			"BidCos-RF/NEW:1/VALUES": {"ACTUAL_TEMPERATURE": map[string]any{"TYPE": "FLOAT"}},
		},
	}
}

func obj(name string, enums []string, ns map[string]string) *meta.Object {
	o := &meta.Object{Name: name, Enums: enums, Meta: map[string]json.RawMessage{}}
	if o.Enums == nil {
		o.Enums = []string{}
	}
	for k, v := range ns {
		o.Meta[k] = json.RawMessage(v)
	}
	return o
}

func store(t *testing.T, objects map[string]*meta.Object) *meta.Store {
	t.Helper()
	d := meta.NewDocument()
	d.Enums["room"].Tree = []*meta.Node{{ID: "bad", Name: "Bad"}}
	d.Objects = objects
	s, err := meta.New(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type result struct {
	iface, old, new string
	err             error
}

// service is a Service whose timers are kept for the test to fire.
func service(st Store, dev Devices) (*Service, chan result, *[]func()) {
	done := make(chan result, 16)
	timers := &[]func(){}
	var mu sync.Mutex
	s := &Service{Store: st, Descriptions: dev, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Retry: []time.Duration{time.Second, time.Minute},
		AfterFunc: func(_ time.Duration, f func()) *time.Timer {
			mu.Lock()
			*timers = append(*timers, f)
			mu.Unlock()
			return time.NewTimer(time.Hour)
		},
		Done: func(iface, old, new string, err error) { done <- result{iface, old, new, err} },
	}
	return s, done, timers
}

func wait(t *testing.T, done chan result) result {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no attempt finished")
	}
	return result{}
}

func names(d *meta.Document) map[string]string {
	out := map[string]string{}
	for ref, o := range d.Objects {
		out[ref] = o.Name
	}
	return out
}

func TestMove(t *testing.T) {
	tests := []struct {
		name    string
		objects map[string]*meta.Object
		want    map[string]string // ref -> name after the move
		rules   string            // the servicemessages namespace on BidCos-RF.NEW; "" = absent
		check   func(t *testing.T, d *meta.Document)
	}{
		{
			name: "device and channels by number, a channel the new device lacks stays, rules filtered",
			objects: map[string]*meta.Object{
				"BidCos-RF.OLD": obj("Thermostat", []string{"room/bad"}, map[string]string{
					"servicemessages": `{"suppressed":["0:LOWBAT","2:LOWBAT"],"until_clear":["1:CONFIG_PENDING"]}`, "ccu-jack": `{"hidden":true}`}),
				"BidCos-RF.OLD:1": obj("Heizung Bad", []string{"room/bad"}, nil),
				"BidCos-RF.OLD:2": obj("Fenster", nil, nil),
				"BidCos-RF.OLDER": obj("Another device", nil, nil),
			},
			want:  map[string]string{"BidCos-RF.NEW": "Thermostat", "BidCos-RF.NEW:1": "Heizung Bad", "BidCos-RF.OLD:2": "Fenster", "BidCos-RF.OLDER": "Another device"},
			rules: `{"suppressed":["0:LOWBAT"]}`,
			check: func(t *testing.T, d *meta.Document) {
				if string(d.Objects["BidCos-RF.NEW"].Meta["ccu-jack"]) != `{"hidden":true}` || len(d.Objects["BidCos-RF.NEW:1"].Enums) != 1 {
					t.Fatalf("the namespaces or rooms did not come along: %+v", d.Objects["BidCos-RF.NEW"])
				}
			},
		},
		{
			name: "the name always moves, a default one with the old address too; the whole-device rule and a sticky one stay",
			objects: map[string]*meta.Object{
				"BidCos-RF.OLD":   obj("HM-CC-RT-DN OLD", nil, map[string]string{"servicemessages": `{"suppressed":["*"],"until_clear":["0:UNREACH"],"x":1}`}),
				"BidCos-RF.OLD:0": obj("OLD:0", nil, nil),
				"BidCos-RF.NEW:1": obj("Mine", nil, nil),
				"BidCos-RF.OLD:1": obj("HM-CC-RT-DN OLD:1", nil, nil),
			},
			want:  map[string]string{"BidCos-RF.NEW": "HM-CC-RT-DN OLD", "BidCos-RF.NEW:0": "OLD:0", "BidCos-RF.NEW:1": "HM-CC-RT-DN OLD:1"},
			rules: `{"suppressed":["*"],"until_clear":["0:UNREACH"],"x":1}`,
		},
		{
			name: "every rule dropped: the namespace goes; a channel without VALUES has no datapoint",
			objects: map[string]*meta.Object{
				"BidCos-RF.OLD": obj("T", nil, map[string]string{"servicemessages": `{"suppressed":["3:LOWBAT","1:LOWBAT"],"until_clear":["5:X"]}`}),
			},
			want: map[string]string{"BidCos-RF.NEW": "T"},
		},
		{
			name: "a value of another shape goes along untouched",
			objects: map[string]*meta.Object{
				"BidCos-RF.OLD": obj("T", nil, map[string]string{"servicemessages": `{"suppressed":"2:LOWBAT"}`}),
			},
			want:  map[string]string{"BidCos-RF.NEW": "T"},
			rules: `{"suppressed":"2:LOWBAT"}`,
		},
		{
			name: "not an object: an entry without a channel stays, as does an array",
			objects: map[string]*meta.Object{
				"BidCos-RF.OLD": obj("T", nil, map[string]string{"servicemessages": `["2:LOWBAT"]`}),
			},
			want:  map[string]string{"BidCos-RF.NEW": "T"},
			rules: `["2:LOWBAT"]`,
		},
		{
			name: "an entry without a channel number stays",
			objects: map[string]*meta.Object{
				"BidCos-RF.OLD": obj("T", nil, map[string]string{"servicemessages": `{"suppressed":["LOWBAT","2:LOWBAT"]}`}),
			},
			want:  map[string]string{"BidCos-RF.NEW": "T"},
			rules: `{"suppressed":["LOWBAT"]}`,
		},
		{
			name: "only channels: the device had no object",
			objects: map[string]*meta.Object{
				"BidCos-RF.OLD:1": obj("Heizung", nil, nil),
			},
			want: map[string]string{"BidCos-RF.NEW:1": "Heizung"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := store(t, tc.objects)
			s, done, _ := service(st, newDevices())
			s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
			if r := wait(t, done); r.err != nil || r.old != "OLD" || r.new != "NEW" {
				t.Fatalf("attempt: %+v", r)
			}
			d := st.Snapshot()
			if got := names(d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("objects\n got %v\nwant %v", got, tc.want)
			}
			if d.Revision != 1 {
				t.Fatalf("the move took revision %d, not one", d.Revision)
			}
			var raw json.RawMessage
			ok := false
			if o := d.Objects["BidCos-RF.NEW"]; o != nil {
				raw, ok = o.Meta[Namespace]
			}
			if tc.rules == "" && ok {
				t.Fatalf("rules %s stayed", raw)
			}
			if tc.rules != "" {
				var a, b any
				_ = json.Unmarshal(raw, &a)
				_ = json.Unmarshal([]byte(tc.rules), &b)
				if !reflect.DeepEqual(a, b) {
					t.Fatalf("rules %s, want %s", raw, tc.rules)
				}
			}
			if tc.check != nil {
				tc.check(t, d)
			}
			// a second replaced finds nothing at the old address and changes nothing
			s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
			if r := wait(t, done); r.err != nil || st.Revision() != 1 {
				t.Fatalf("second attempt: %+v at revision %d", r, st.Revision())
			}
		})
	}
}

func TestNothingToMoveAsksNobody(t *testing.T) {
	st := store(t, map[string]*meta.Object{"BidCos-RF.OTHER": obj("X", nil, nil)})
	dev := newDevices()
	s, done, _ := service(st, dev)
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
	if r := wait(t, done); r.err != nil || dev.calls != 0 || st.Revision() != 0 {
		t.Fatalf("%+v, %d calls", r, dev.calls)
	}
}

func TestIgnored(t *testing.T) {
	st := store(t, map[string]*meta.Object{"BidCos-RF.OLD": obj("X", nil, nil)})
	s, done, _ := service(st, newDevices())
	for _, a := range [][]string{nil, {"OLD"}, {"OLD", ""}, {"", "NEW"}, {"OLD", "OLD"}} {
		s.Devices("BidCos-RF", "replaced", a)
	}
	s.Devices("BidCos-RF", "deleted", []string{"OLD"})
	s.Interface("BidCos-RF", "down", time.Now())
	s.Event(rpcsub.Event{})
	select {
	case r := <-done:
		t.Fatalf("an attempt ran: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
}

// The new device cannot be read yet: the move waits, and a newDevices, an interface up or the
// timer tries it again; the schedule's end gives up and leaves the objects where they are.
func TestWaitsForTheNewDevice(t *testing.T) {
	st := store(t, map[string]*meta.Object{"BidCos-RF.OLD": obj("X", nil, nil)})
	dev := newDevices()
	dev.set(errors.New("connection refused"))
	s, done, timers := service(st, dev)
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
	if r := wait(t, done); r.err == nil {
		t.Fatal("an attempt without the device succeeded")
	}
	if len(*timers) != 1 {
		t.Fatalf("%d timers", len(*timers))
	}
	// an unrelated announcement and another interface's start do nothing
	s.Devices("BidCos-RF", "new", []string{"OTHER"})
	s.Devices("HmIP-RF", "new", []string{"NEW"})
	s.Interface("HmIP-RF", "up", time.Now())
	select {
	case r := <-done:
		t.Fatalf("an attempt ran: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	// the interface comes up: still failing, the second timer
	s.Interface("BidCos-RF", "up", time.Now())
	if r := wait(t, done); r.err == nil || len(*timers) != 2 {
		t.Fatalf("%+v, %d timers", r, len(*timers))
	}
	// the new device is announced and can be read
	dev.set(nil)
	s.Devices("BidCos-RF", "new", []string{"NEW:1"})
	if r := wait(t, done); r.err != nil {
		t.Fatal(r.err)
	}
	if _, err := st.GetObject("BidCos-RF.NEW"); err != nil {
		t.Fatal("not moved")
	}
	// a stale timer finds the move done
	(*timers)[0]()
	select {
	case r := <-done:
		t.Fatalf("a done move ran again: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestGivesUp(t *testing.T) {
	st := store(t, map[string]*meta.Object{"BidCos-RF.OLD": obj("X", nil, nil)})
	dev := newDevices()
	dev.set(errors.New("connection refused"))
	s, done, timers := service(st, dev)
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
	wait(t, done)
	for i := 0; i < 2; i++ {
		go (*timers)[i]()
		if r := wait(t, done); r.err == nil {
			t.Fatal("succeeded")
		}
	}
	if len(*timers) != 2 {
		t.Fatalf("%d timers after the schedule's end", len(*timers))
	}
	s.mu.Lock()
	n := len(s.pending)
	s.mu.Unlock()
	if n != 0 {
		t.Fatal("still waiting after the schedule")
	}
	if _, err := st.GetObject("BidCos-RF.OLD"); err != nil {
		t.Fatal("the old object went")
	}
}

func TestChannelValuesUnreadableWaits(t *testing.T) {
	st := store(t, map[string]*meta.Object{"BidCos-RF.OLD": obj("X", nil, map[string]string{"servicemessages": `{"suppressed":["0:LOWBAT"]}`})})
	dev := newDevices()
	dev.failVal = errors.New("timeout")
	s, done, _ := service(st, dev)
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
	if r := wait(t, done); r.err == nil || st.Revision() != 0 {
		t.Fatalf("moved without the datapoints: %+v", r)
	}
	// a channel description that fails
	delete(dev.devices, "BidCos-RF/NEW:0")
	dev.failVal = nil
	s.Interface("BidCos-RF", "restarted", time.Now())
	if r := wait(t, done); r.err == nil || st.Revision() != 0 {
		t.Fatalf("moved without the channel: %+v", r)
	}
}

func TestNewAddressIsAChannel(t *testing.T) {
	st := store(t, map[string]*meta.Object{"BidCos-RF.OLD": obj("X", nil, nil)})
	s, done, timers := service(st, newDevices())
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW:9"})
	if r := wait(t, done); !errors.Is(r.err, errPermanent) || len(*timers) != 0 || st.Revision() != 0 {
		t.Fatalf("%+v", r)
	}
}

type failingStore struct{ *meta.Store }

func (failingStore) MoveObjects(*uint64, []meta.Move) (uint64, bool, error) {
	return 0, false, errors.New("disk full")
}

func TestStoreRefusal(t *testing.T) {
	st := store(t, map[string]*meta.Object{"BidCos-RF.OLD": obj("X", nil, nil)})
	s, done, timers := service(failingStore{st}, newDevices())
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
	if r := wait(t, done); r.err == nil || len(*timers) != 1 {
		t.Fatalf("%+v", r)
	}
}

// A newer replacement of the same device takes the place of the one that waits.
func TestNewerReplacementWins(t *testing.T) {
	st := store(t, map[string]*meta.Object{"BidCos-RF.OLD": obj("X", nil, nil)})
	dev := newDevices()
	dev.devices["BidCos-RF/NEW2"] = paramsets.Device{Address: "NEW2", Type: "T"}
	dev.set(errors.New("down"))
	s, done, timers := service(st, dev)
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
	wait(t, done)
	dev.set(nil)
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW2"})
	if r := wait(t, done); r.err != nil || r.new != "NEW2" {
		t.Fatalf("%+v", r)
	}
	(*timers)[0]() // the first replacement's timer: no longer the one that waits
	select {
	case r := <-done:
		t.Fatalf("the superseded move ran: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := st.GetObject("BidCos-RF.NEW2"); err != nil {
		t.Fatal("not moved to the newer successor")
	}
}

func TestDefaults(t *testing.T) {
	s := &Service{}
	if s.log() == nil {
		t.Fatal("no logger")
	}
	ctx, cancel := s.ctx()
	defer cancel()
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > 31*time.Second {
		t.Fatal("no default timeout")
	}
	// the real clock and schedule
	st := store(t, map[string]*meta.Object{"BidCos-RF.OLD": obj("X", nil, nil)})
	dev := newDevices()
	dev.set(errors.New("down"))
	done := make(chan struct{}, 1)
	s = &Service{Store: st, Descriptions: dev, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Done: func(string, string, string, error) { done <- struct{}{} }}
	s.Devices("BidCos-RF", "replaced", []string{"OLD", "NEW"})
	<-done
	s.mu.Lock()
	j := s.pending["BidCos-RF/OLD"]
	ok := j != nil && j.timer != nil && j.tries == 1
	if j != nil && j.timer != nil {
		j.timer.Stop()
	}
	s.mu.Unlock()
	if !ok {
		t.Fatal("no retry on the default schedule")
	}
}
