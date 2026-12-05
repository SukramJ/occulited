package literpc

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/hobbyquaker/occulited/internal/auth"
	"github.com/hobbyquaker/occulited/internal/rpcsub"
	"github.com/mdzio/go-hmccu/v2/itf/xmlrpc"
)

// A suppression as lite-rpc sees it (occulited task 224): it answers "own" itself, masks
// getValue(…, UNREACH) to false and keeps UNREACH=1 events away from the streams.
type stubSuppression struct {
	mu      sync.Mutex
	on      bool
	handled []string
}

func (s *stubSuppression) active() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.on }

func (s *stubSuppression) IsMethod(c Call) bool { return c.Method == "own" || c.Method == "ownFault" }

func (s *stubSuppression) Handle(_ context.Context, iface string, c Call, send func(Call) (*xmlrpc.Value, error)) (*xmlrpc.Value, bool, error) {
	s.mu.Lock()
	s.handled = append(s.handled, iface+" "+c.Method)
	s.mu.Unlock()
	if c.Method == "ownFault" {
		return nil, true, &Fault{Code: -5, Message: "Unknown parameter"}
	}
	return xmlrpc.NewString("answered here"), true, nil
}

func (s *stubSuppression) Mask(_ string, c Call, v *xmlrpc.Value) *xmlrpc.Value {
	if s.active() && c.Method == "getValue" && len(c.Params) == 2 && xmlrpc.Q(c.Params[1]).String() == "UNREACH" {
		return xmlrpc.NewBool(false)
	}
	return v
}

func (s *stubSuppression) Drop(m rpcsub.Message) bool {
	return s.active() && m.Type == "event" && m.Key == "UNREACH" && fmt.Sprint(m.Value) == "1"
}

func TestSuppressionTiers(t *testing.T) {
	for m, want := range map[string]auth.Scope{"getSuppressedServiceMessages": auth.ScopeRPCRead, "suppressServiceMessages": auth.ScopeRPCConfigure} {
		if got := Tier(Call{Method: m}); got != want {
			t.Errorf("Tier(%s) = %s, want %s", m, got, want)
		}
	}
}

func TestSuppressionOnTheAnswers(t *testing.T) {
	sup := &stubSuppression{on: true}
	_, svc, _ := rig(t, Config{})
	svc.SetSuppression(sup)
	i, _ := svc.Lookup("HmIP-RF")
	ctx := context.Background()
	get := func(key string) Call {
		return Call{Method: "getValue", Params: []*xmlrpc.Value{xmlrpc.NewString("ABC0000001:0"), xmlrpc.NewString(key)}}
	}
	v, err := svc.Forward(ctx, i, get("UNREACH"))
	if err != nil || ToJSON(v) != false {
		t.Fatalf("masked getValue: %v %v", ToJSON(v), err)
	}
	if v, err = svc.Forward(ctx, i, get("NAME")); err != nil || ToJSON(v) != "Küche" {
		t.Fatalf("another getValue: %v %v", ToJSON(v), err)
	}
	if v, err = svc.Forward(ctx, i, Call{Method: "own"}); err != nil || ToJSON(v) != "answered here" {
		t.Fatalf("a method of lite-rpc's own: %v %v", ToJSON(v), err)
	}
	var f *Fault
	if _, err = svc.Forward(ctx, i, Call{Method: "ownFault"}); !asFault(err, &f) || f.Code != -5 {
		t.Fatalf("its fault: %v", err)
	}
	// a multicall with a method of lite-rpc's own is taken apart: each inner call by itself, the
	// values wrapped as the convention has it, a fault as its struct
	inner := func(m string, ps ...interface{}) *xmlrpc.Value {
		v, _ := xmlrpc.NewMap(map[string]interface{}{"methodName": m, "params": ps})
		return v
	}
	multi := func(calls ...*xmlrpc.Value) Call {
		return Call{Method: "system.multicall", Params: []*xmlrpc.Value{{Array: &xmlrpc.Array{Data: calls}}}}
	}
	v, err = svc.Forward(ctx, i, multi(inner("own"), inner("getValue", "ABC0000001:0", "UNREACH"), inner("ownFault"), inner("getValue", "NOPE:1", "X")))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ToJSON(v)); got != "[[answered here] [false] map[faultCode:-5 faultString:Unknown parameter] map[faultCode:-2 faultString:Unknown instance]]" {
		t.Fatalf("multicall taken apart: %s", got)
	}
	// one without is sent as it is, and its answer masked per inner call
	v, err = svc.Forward(ctx, i, multi(inner("getValue", "ABC0000001:0", "UNREACH"), inner("getValue", "ABC0000001:0", "NAME")))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ToJSON(v)); got != "[false Küche]" {
		t.Fatalf("multicall masked: %s", got)
	}
	// the result elements in the convention's one-element arrays
	one := func(v *xmlrpc.Value) *xmlrpc.Value {
		return &xmlrpc.Value{Array: &xmlrpc.Array{Data: []*xmlrpc.Value{v}}}
	}
	msg, _ := xmlrpc.NewSlice([]interface{}{"A:0", "UNREACH", true})
	for _, c := range []struct {
		method string
		e      *xmlrpc.Value
		want   bool
	}{
		{"getValue", one(xmlrpc.NewBool(true)), true},
		{"getValue", xmlrpc.NewBool(true), false},
		{"getParamset", one(&xmlrpc.Value{Struct: &xmlrpc.Struct{}}), true},
		{"getServiceMessages", one(one(msg)), true},                              // [[ [A:0 UNREACH true] ]]
		{"getServiceMessages", one(&xmlrpc.Value{Array: &xmlrpc.Array{}}), true}, // [[]]
		{"getServiceMessages", one(msg), false},                                  // [ [A:0 UNREACH true] ] is the bare list
		{"getServiceMessages", &xmlrpc.Value{Array: &xmlrpc.Array{}}, false},
	} {
		if got := wrappedResult(c.method, c.e); got != c.want {
			t.Errorf("wrappedResult(%s, %v) = %v", c.method, ToJSON(c.e), got)
		}
	}
	// Direct goes past all of it
	if v, err = svc.Direct(ctx, "HmIP-RF", "getValue", xmlrpc.NewString("ABC0000001:0"), xmlrpc.NewString("UNREACH")); err != nil || ToJSON(v) != "Küche" {
		t.Fatalf("direct: %v %v", ToJSON(v), err)
	}
	if _, err = svc.Direct(ctx, "Nope", "getValue"); err == nil || !isDown(err) {
		t.Fatalf("direct to no interface: %v", err)
	}
	// an addon's own interface is left alone
	a := i
	a.Addon = "logic"
	if _, err = svc.Forward(ctx, a, Call{Method: "own"}); err == nil {
		t.Fatal("a method of lite-rpc's own answered on an addon's interface")
	}
	if v, err = svc.Forward(ctx, a, get("UNREACH")); err != nil || ToJSON(v) != "Küche" {
		t.Fatalf("masked on an addon's interface: %v %v", ToJSON(v), err)
	}
	if got := strings.Join(sup.handled, ","); got != "HmIP-RF own,HmIP-RF ownFault,HmIP-RF own,HmIP-RF ownFault" {
		t.Fatalf("handled: %s", got)
	}
}

// The streams: a suppressed message's event stays away, live and in a replay - by the
// suppressions as they stand when the client reads - and a message for the clients alone passes
// the streams but no handler.
func TestSuppressionOnTheStream(t *testing.T) {
	sup := &stubSuppression{on: true}
	fd, svc, sub := rig(t, Config{})
	svc.SetSuppression(sup)
	st, err := svc.Open(Subject{Kind: "token", Name: "ha"}, "sse", "", Filter{Types: []string{"event"}})
	if err != nil {
		t.Fatal(err)
	}
	sink := &recSink{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx, st, RunOptions{}, sink)
	sink.wait(t, 1)
	first := strings.Fields(sink.msgs[0])[1]
	fd.send(t, [][3]string{{"ABC0000001:0", "UNREACH", "1"}, {"ABC0000001:0", "LOW_BAT", "1"}, {"ABC0000001:0", "UNREACH", "0"}}, false)
	// the value the clients are to hold, from the suppression itself
	sub.Publish(rpcsub.Message{Type: "event", Interface: "HmIP-RF", Address: "ABC0000001:0", Key: "CONFIG_PENDING", Value: false, ClientsOnly: true})
	sink.wait(t, 4)
	sink.mu.Lock()
	got := strings.Join(sink.msgs[1:], "\n")
	sink.mu.Unlock()
	if strings.Contains(got, `"key":"UNREACH","ts":`) && strings.Contains(got, `"value":"1"`) && !strings.Contains(got, `"key":"LOW_BAT"`) {
		t.Fatalf("live: %s", got)
	}
	if n := strings.Count(got, `"key":"UNREACH"`); n != 1 || !strings.Contains(got, `"key":"LOW_BAT"`) || !strings.Contains(got, `"key":"CONFIG_PENDING"`) {
		t.Fatalf("live: %d UNREACH events in\n%s", n, got)
	}
	// a replay is masked the same way ...
	replay := func() string {
		st2, err := svc.Open(Subject{Kind: "token", Name: "replay"}, "sse", "", Filter{Types: []string{"event"}})
		if err != nil {
			t.Fatal(err)
		}
		s2 := &recSink{}
		c2, cancel2 := context.WithCancel(context.Background())
		done := make(chan string, 1)
		go func() { done <- svc.Run(c2, st2, RunOptions{LastEventID: first}, s2) }()
		s2.wait(t, 4)
		cancel2()
		<-done
		s2.mu.Lock()
		defer s2.mu.Unlock()
		return strings.Join(s2.msgs[1:], "\n")
	}
	if r := replay(); strings.Count(r, `"key":"UNREACH"`) != 1 {
		t.Fatalf("replay while suppressed:\n%s", r)
	}
	// ... and by the suppressions as they stand now: lifted, the ring gives what it holds
	sup.mu.Lock()
	sup.on = false
	sup.mu.Unlock()
	if r := replay(); strings.Count(r, `"key":"UNREACH"`) != 2 {
		t.Fatalf("replay after the lift:\n%s", r)
	}
}
