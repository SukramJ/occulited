package devstate

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/hobbyquaker/occulited/internal/addoniface"
	"github.com/hobbyquaker/occulited/internal/rpcsub"
)

func TestTyped(t *testing.T) {
	for _, c := range []struct {
		typ  string
		in   any
		want any
		ok   bool
	}{
		{"BOOL", "false", false, true}, {"BOOL", "true", true, true}, {"ACTION", "1", true, true}, {"BOOL", " 0 ", false, true},
		{"BOOL", "20.0", nil, false}, {"BOOL", "", nil, false},
		{"FLOAT", "20.0", 20.0, true}, {"FLOAT", "21", 21.0, true}, {"FLOAT", "warm", nil, false}, {"FLOAT", "NaN", nil, false},
		{"INTEGER", "12", 12, true}, {"ENUM", "0", 0, true}, {"INTEGER", "3.0", 3, true}, {"INTEGER", "3.5", nil, false}, {"ENUM", "", nil, false},
		{"STRING", "20.0", "20.0", true}, {"", "false", "false", true}, {"SOMETHING", "x", "x", true},
		// only a string is ever changed
		{"BOOL", true, true, true}, {"FLOAT", 21, 21, true}, {"BOOL", 1, 1, true}, {"FLOAT", nil, nil, true},
	} {
		got, ok := Typed(c.typ, c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("Typed(%s, %#v) = %#v %v, want %#v %v", c.typ, c.in, got, ok, c.want, c.ok)
		}
	}
}

// groupTypes is the paramset TYPE of the heating groups' datapoints, as a description cache says
// it; asked collects what the store asked with ask set.
func groupTypes(asked *[]string) func(context.Context, string, string, string, bool) string {
	types := map[string]string{
		"SET_TEMPERATURE": "FLOAT", "ACTUAL_TEMPERATURE": "FLOAT", "ACTUAL_HUMIDITY": "INTEGER", "CONTROL_MODE": "ENUM",
		"LOWBAT": "BOOL", "UNREACH": "BOOL", "DEVICE_IN_BOOTLOADER": "BOOL", "STATE": "BOOL", "INFO_MSG": "STRING",
	}
	return func(_ context.Context, iface, channel, dp string, ask bool) string {
		if ask && asked != nil {
			*asked = append(*asked, channel+"."+dp)
		}
		if iface != GroupsInterface {
			return ""
		}
		return types[dp]
	}
}

// occulited B-207: the virtual heating groups' channels are swept like HmIP-RF's - the climate
// channel :1 is in the store without an event - and what hmipserver answers as untyped strings is
// kept by its type; a string that is no value of the type is not kept, and an entry that held one
// goes.
func TestSweepTheGroups(t *testing.T) {
	if !Swept(GroupsInterface) {
		t.Fatal("the groups are not swept")
	}
	var asked []string
	s := &Store{Now: func() time.Time { return at(1000) }, TypeOf: groupTypes(&asked)}
	// what an older occulited kept from the maintenance channel's reads: strings
	s.RestoreEntries(map[string]map[string][]byte{GroupsInterface: {
		"INT0000001:0\x00LOWBAT":               encode(&entry{value: "false", ts: at(0), lc: at(0)}),
		"INT0000001:0\x00DEVICE_IN_BOOTLOADER": encode(&entry{value: "20.0", ts: at(0), lc: at(0)}),
	}})
	src := &fakeSource{
		channels: map[string][]string{GroupsInterface: {"INT0000001:0", "INT0000001:1", "INT0000001:2"}},
		values: map[string]map[string]any{
			"INT0000001:0": {"LOWBAT": "false", "UNREACH": "false", "DEVICE_IN_BOOTLOADER": "20.0", "RSSI_DEVICE": "20.0"},
			"INT0000001:1": {"SET_TEMPERATURE": 21.5, "ACTUAL_TEMPERATURE": "19.5", "ACTUAL_HUMIDITY": "45", "CONTROL_MODE": "0", "PARTY_MODE_SUBMIT": ""},
			"INT0000001:2": {"STATE": "false"},
		},
	}
	var msgs []rpcsub.Message
	s.sweepOne(context.Background(), src, GroupsInterface, func(m rpcsub.Message) { msgs = append(msgs, m) }, time.Millisecond)
	if fmt.Sprint(src.reads) != "[INT0000001:0 INT0000001:1 INT0000001:2]" {
		t.Fatalf("reads %v", src.reads)
	}
	for dp, want := range map[string]any{"SET_TEMPERATURE": 21.5, "ACTUAL_TEMPERATURE": 19.5, "ACTUAL_HUMIDITY": 45, "CONTROL_MODE": 0} {
		e, ok := s.Get(GroupsInterface, "INT0000001:1", dp)
		if !ok || e.Value != want || !e.Confirmed || e.Source != SourceSweep {
			t.Errorf("%s: %#v %v, want %#v", dp, e.Value, ok, want)
		}
	}
	if e, _ := s.Get(GroupsInterface, "INT0000001:0", "LOWBAT"); e.Value != false || !e.Confirmed {
		t.Errorf("LOWBAT %+v", e)
	}
	if e, _ := s.Get(GroupsInterface, "INT0000001:0", "UNREACH"); e.Value != false {
		t.Errorf("UNREACH %+v", e)
	}
	if e, _ := s.Get(GroupsInterface, "INT0000001:2", "STATE"); e.Value != false {
		t.Errorf("STATE %+v", e)
	}
	if e, ok := s.Get(GroupsInterface, "INT0000001:0", "DEVICE_IN_BOOTLOADER"); ok {
		t.Errorf("a BOOL \"20.0\" is kept: %+v", e)
	}
	for _, m := range msgs {
		if _, isString := m.Value.(string); isString {
			t.Errorf("a string on the stream: %+v", m)
		}
	}
	if len(msgs) != 7 {
		t.Errorf("%d state messages, want 7: %+v", len(msgs), msgs)
	}
	if len(asked) == 0 {
		t.Error("the sweep did not ask for the descriptions")
	}
	// the dropped entry's deletion reaches the file
	if !s.deleted[key(GroupsInterface, "INT0000001:0", "DEVICE_IN_BOOTLOADER")] {
		t.Error("the dropped entry is not marked deleted")
	}
}

// An event's string is cast in the store and on the stream; an event does not wait for a
// description (ask false); a string that is no value of the type is not kept.
func TestEnrichCastsStrings(t *testing.T) {
	var asked []string
	s := &Store{TypeOf: groupTypes(&asked)}
	m := rpcsub.Message{Type: "event", Interface: GroupsInterface, Address: "INT0000001:1", Key: "SET_TEMPERATURE", Value: "19.0"}
	s.Enrich(&m, at(1))
	if m.Value != 19.0 || m.LC == "" {
		t.Errorf("the stream's event: %+v", m)
	}
	if e, _ := s.Get(GroupsInterface, "INT0000001:1", "SET_TEMPERATURE"); e.Value != 19.0 || e.Source != SourceEvent {
		t.Errorf("%+v", e)
	}
	bad := rpcsub.Message{Type: "event", Interface: GroupsInterface, Address: "INT0000001:0", Key: "LOWBAT", Value: "20.0"}
	s.Enrich(&bad, at(2))
	if _, ok := s.Get(GroupsInterface, "INT0000001:0", "LOWBAT"); ok || bad.Value != "20.0" || bad.LC != "" {
		t.Errorf("a BOOL \"20.0\" was kept or changed: %+v", bad)
	}
	// a STRING datapoint and an interface without a known type stay as they come
	str := rpcsub.Message{Type: "event", Interface: GroupsInterface, Address: "INT0000001:1", Key: "INFO_MSG", Value: "20.0"}
	s.Enrich(&str, at(3))
	other := rpcsub.Message{Type: "event", Interface: "HmIP-RF", Address: "A:1", Key: "STATE", Value: "false"}
	s.Enrich(&other, at(3))
	if str.Value != "20.0" || other.Value != "false" {
		t.Errorf("%+v %+v", str, other)
	}
	// an addon's interface is taken as it reports, its descriptions are not looked at
	logic := rpcsub.Message{Type: "event", Interface: "Logic", Address: "V:1", Key: "LOWBAT", Value: "false"}
	addoniface.Set([]addoniface.Entry{{Name: "Logic", Addon: "logic", URL: "xmlrpc://127.0.0.1:39310"}})
	t.Cleanup(func() { addoniface.Set(nil) })
	s.Enrich(&logic, at(4))
	if logic.Value != "false" {
		t.Errorf("%+v", logic)
	}
	if len(asked) != 0 {
		t.Errorf("an event asked for a description: %v", asked)
	}
}

// The maintenance channel's reads (the service-message store's) are cast before they are compared:
// an entry kept as "false" becomes false once the type is known, and does not change again.
func TestReconcileCastsStrings(t *testing.T) {
	s := &Store{}
	if n := s.Reconcile(GroupsInterface, "INT0000001:0", map[string]any{"LOWBAT": "false"}, at(1), nil); n != 1 {
		t.Fatalf("first read: %d", n)
	}
	if e, _ := s.Get(GroupsInterface, "INT0000001:0", "LOWBAT"); e.Value != "false" {
		t.Fatalf("without a type the value is kept as it came: %+v", e)
	}
	s.TypeOf = groupTypes(nil)
	var msgs []rpcsub.Message
	if n := s.Reconcile(GroupsInterface, "INT0000001:0", map[string]any{"LOWBAT": "false", "DEVICE_IN_BOOTLOADER": "20.0"}, at(2), func(m rpcsub.Message) { msgs = append(msgs, m) }); n != 1 {
		t.Fatalf("the read with the type known: %d", n)
	}
	if e, _ := s.Get(GroupsInterface, "INT0000001:0", "LOWBAT"); e.Value != false {
		t.Fatalf("%+v", e)
	}
	if len(msgs) != 1 || msgs[0].Value != false {
		t.Fatalf("%+v", msgs)
	}
	if n := s.Reconcile(GroupsInterface, "INT0000001:0", map[string]any{"LOWBAT": "false"}, at(3), nil); n != 0 {
		t.Fatalf("the same value again: %d", n)
	}
}

// occulited B-208: a group without members sends no event for a write, so a channel written
// through occulited is read again - through the sweep's source, which decides what may be read.
func TestRereadAfterAWrite(t *testing.T) {
	s := &Store{TypeOf: groupTypes(nil)}
	s.observe(GroupsInterface, "INT0000001:1", "SET_TEMPERATURE", 21.5, time.Now().Add(-time.Hour), SourceSweep)
	s.observe(GroupsInterface, "INT0000009:1", "SET_TEMPERATURE", 17.0, time.Now().Add(-time.Hour), SourceSweep)
	src := &fakeSource{
		// INT0000009 is a group the source does not list (a BidCos group with BidCos devices paired)
		channels: map[string][]string{GroupsInterface: {"INT0000001:0", "INT0000001:1"}},
		values:   map[string]map[string]any{"INT0000001:1": {"SET_TEMPERATURE": 23.0}, "INT0000009:1": {"SET_TEMPERATURE": 30.0}, "B:1": {"STATE": true}},
	}
	s.Reread(GroupsInterface, "INT0000001:1") // before the loop runs: kept
	s.Reread(GroupsInterface, "INT0000009:1")
	s.Reread("BidCos-RF", "B:1")
	s.Reread(GroupsInterface, "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var msgs []rpcsub.Message
	go func() {
		defer close(done)
		s.RunSweeps(ctx, src, func(m rpcsub.Message) { msgs = append(msgs, m) }, time.Millisecond)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if e, _ := s.Get(GroupsInterface, "INT0000001:1", "SET_TEMPERATURE"); e.Value == 23.0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	src.mu.Lock()
	reads := fmt.Sprint(src.reads)
	src.mu.Unlock()
	if reads != "[INT0000001:1]" {
		t.Errorf("reads %s", reads)
	}
	if e, _ := s.Get(GroupsInterface, "INT0000001:1", "SET_TEMPERATURE"); e.Value != 23.0 || e.Previous != 21.5 {
		t.Errorf("%+v", e)
	}
	if e, _ := s.Get(GroupsInterface, "INT0000009:1", "SET_TEMPERATURE"); e.Value != 17.0 {
		t.Errorf("a channel the source does not list was read: %+v", e)
	}
	if len(msgs) != 1 || msgs[0].Type != "state" || msgs[0].Value != 23.0 {
		t.Errorf("messages %+v", msgs)
	}
}
