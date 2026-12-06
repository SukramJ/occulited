package svcmask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hobbyquaker/occulited/internal/interfaces"
	"github.com/hobbyquaker/occulited/internal/literpc"
	"github.com/hobbyquaker/occulited/internal/meta"
	"github.com/hobbyquaker/occulited/internal/rpcsub"
	"github.com/hobbyquaker/occulited/internal/servicemsg"
	"github.com/mdzio/go-hmccu/v2/itf/xmlrpc"
)

// A fake interface process with two devices. Without own it is like rfd: no suppression of its
// own. With own it has the two methods as the HmIP interface was measured to behave: "" takes
// a subset of the boolean service parameters and is kept apart from the names, a name with false
// does not undo "", "" with false clears everything, an integer parameter is never taken, any
// address string is accepted and kept, and a suppressed parameter reads as false.
type fakeIface struct {
	mu     sync.Mutex
	own    bool
	values map[string]map[string]any
	all    map[string]bool            // channel -> suppressed with ""
	names  map[string]map[string]bool // channel -> suppressed by name
	calls  []string                   // the suppress calls it got
	down   bool
	srv    *httptest.Server
}

const (
	dev1 = "DEV0000001"
	dev2 = "DEV0000002"
)

var subset = []string{"CONFIG_PENDING", "UNREACH"} // what "" takes

func newFake(t *testing.T, own bool) *fakeIface {
	f := &fakeIface{own: own, values: map[string]map[string]any{}, all: map[string]bool{}, names: map[string]map[string]bool{}}
	d := &xmlrpc.BasicDispatcher{}
	d.AddSystemMethods()
	d.HandleFunc("init", func(*xmlrpc.Value) (*xmlrpc.Value, error) { return xmlrpc.NewString(""), nil })
	d.HandleFunc("ping", func(*xmlrpc.Value) (*xmlrpc.Value, error) { return xmlrpc.NewBool(true), nil })
	desc := func(addr, typ, parent string) *xmlrpc.Value {
		m := map[string]interface{}{"ADDRESS": addr, "TYPE": typ, "PARENT": parent, "CHILDREN": []interface{}{}, "FIRMWARE": "1.0", "AVAILABLE_FIRMWARE": ""}
		if parent == "" {
			m["CHILDREN"] = []interface{}{addr + ":0", addr + ":1"}
		}
		v, _ := xmlrpc.NewMap(m)
		return v
	}
	known := func(addr string) bool {
		return addr == dev1+":0" || addr == dev1+":1" || addr == dev2+":0" || addr == dev2+":1"
	}
	d.HandleFunc("listDevices", func(*xmlrpc.Value) (*xmlrpc.Value, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			return nil, &xmlrpc.MethodError{Code: -1, Message: "Failure"}
		}
		return &xmlrpc.Value{Array: &xmlrpc.Array{Data: []*xmlrpc.Value{
			desc(dev1, "HM-Sec-SC", ""), desc(dev1+":0", "MAINTENANCE", dev1), desc(dev1+":1", "SHUTTER_CONTACT", dev1),
			desc(dev2, "HM-Sec-SC", ""), desc(dev2+":0", "MAINTENANCE", dev2), desc(dev2+":1", "SHUTTER_CONTACT", dev2),
		}}}, nil
	})
	d.HandleFunc("getParamsetDescription", func(args *xmlrpc.Value) (*xmlrpc.Value, error) {
		addr := xmlrpc.Q(args).Idx(0).String()
		if !known(addr) {
			return nil, &xmlrpc.MethodError{Code: -2, Message: "Unknown instance"}
		}
		p := func(flags int, typ string) map[string]interface{} {
			return map[string]interface{}{"FLAGS": flags, "TYPE": typ}
		}
		if strings.HasSuffix(addr, ":1") {
			v, _ := xmlrpc.NewMap(map[string]interface{}{"STATE": p(1, "BOOL"), "ERROR": p(9, "ENUM")})
			return v, nil
		}
		v, _ := xmlrpc.NewMap(map[string]interface{}{"UNREACH": p(9, "BOOL"), "STICKY_UNREACH": p(25, "BOOL"), "LOWBAT": p(9, "BOOL"),
			"CONFIG_PENDING": p(9, "BOOL"), "ERROR_CODE": p(9, "INTEGER"), "RSSI_DEVICE": p(1, "INTEGER")})
		return v, nil
	})
	value := func(addr, key string) any {
		v := f.values[addr][key]
		if b, ok := v.(bool); ok && b && (f.names[addr][key] || (f.all[addr] && contains(subset, key))) {
			return false // the process's own suppression: nobody sees the state
		}
		return v
	}
	d.HandleFunc("getParamset", func(args *xmlrpc.Value) (*xmlrpc.Value, error) {
		addr := xmlrpc.Q(args).Idx(0).String()
		f.mu.Lock()
		defer f.mu.Unlock()
		if !known(addr) {
			return nil, &xmlrpc.MethodError{Code: -2, Message: "Unknown instance"}
		}
		vals := map[string]interface{}{}
		for k := range f.values[addr] {
			vals[k] = value(addr, k)
		}
		v, _ := xmlrpc.NewMap(vals)
		return v, nil
	})
	d.HandleFunc("getValue", func(args *xmlrpc.Value) (*xmlrpc.Value, error) {
		q := xmlrpc.Q(args)
		f.mu.Lock()
		defer f.mu.Unlock()
		return xmlrpc.NewValue(value(q.Idx(0).String(), q.Idx(1).String()))
	})
	d.HandleFunc("getServiceMessages", func(*xmlrpc.Value) (*xmlrpc.Value, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var list []interface{}
		var addrs []string
		for a := range f.values {
			addrs = append(addrs, a)
		}
		sort.Strings(addrs)
		for _, a := range addrs {
			var keys []string
			for k := range f.values[a] {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if v := value(a, k); servicemsg.Active(v) && k != "RSSI_DEVICE" && k != "STATE" {
					list = append(list, []interface{}{a, k, v})
				}
			}
		}
		return xmlrpc.NewSlice(list)
	})
	if own {
		d.HandleFunc(MethodSuppress, func(args *xmlrpc.Value) (*xmlrpc.Value, error) {
			q := xmlrpc.Q(args)
			addr, name, on := q.Idx(0).String(), q.Idx(1).String(), q.Idx(2).Bool()
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, fmt.Sprintf("%s %q %v", addr, name, on))
			if !strings.HasPrefix(addr, "DEV") {
				return nil, &xmlrpc.MethodError{Code: -2, Message: "Invalid device"}
			}
			switch {
			case name == "" && on:
				f.all[addr] = true
			case name == "":
				delete(f.all, addr)
				delete(f.names, addr)
			case on && (name == "UNREACH" || name == "LOWBAT" || name == "CONFIG_PENDING"):
				if f.names[addr] == nil {
					f.names[addr] = map[string]bool{}
				}
				f.names[addr][name] = true
			case !on:
				delete(f.names[addr], name)
			}
			return xmlrpc.NewString(""), nil
		})
		d.HandleFunc(MethodList, func(args *xmlrpc.Value) (*xmlrpc.Value, error) {
			addr := xmlrpc.Q(args).Idx(0).String()
			f.mu.Lock()
			defer f.mu.Unlock()
			var out []string
			if f.all[addr] {
				out = append(out, subset...)
			}
			for n := range f.names[addr] {
				out = append(out, n)
			}
			return xmlrpc.NewStrings(normal(out)), nil
		})
	}
	f.srv = httptest.NewServer(&xmlrpc.Handler{Dispatcher: d})
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIface) set(ch string, vals map[string]any) {
	f.mu.Lock()
	f.values[ch] = vals
	f.mu.Unlock()
}

func (f *fakeIface) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string{}, f.calls...)
	f.calls = nil
	return out
}

// rig is everything wired as cmd/occulited does: the fake behind lite-rpc, the service-message
// store sweeping it, a metadata store, and the suppression between them.
type rigT struct {
	t      *testing.T
	fake   *fakeIface
	lite   *literpc.Service
	iface  literpc.Interface
	msgs   *servicemsg.Store
	meta   *meta.Store
	svc    *Service
	mu     sync.Mutex
	events []rpcsub.Message
	views  int
}

const ifName = "BidCos-RF"

func newRig(t *testing.T, own bool) *rigT {
	t.Helper()
	r := &rigT{t: t, fake: newFake(t, own)}
	url := "xmlrpc://" + strings.TrimPrefix(r.fake.srv.URL, "http://")
	list := filepath.Join(t.TempDir(), "InterfacesList.xml")
	_ = os.WriteFile(list, []byte(`<interfaces><ipc><name>`+ifName+`</name><url>`+url+`</url></ipc></interfaces>`), 0o644)
	sub := rpcsub.New(rpcsub.Config{Listen: "127.0.0.1:0", Interfaces: list, Watch: 50 * time.Millisecond, PingAfter: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = sub.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	r.lite = literpc.New(literpc.Config{Sub: sub})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if i, ok := r.lite.Lookup(ifName); ok && i.Running {
			r.iface = i
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the subscriber did not register")
		}
		time.Sleep(20 * time.Millisecond)
	}
	store, err := meta.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.meta = store
	r.msgs = &servicemsg.Store{Interfaces: func() []interfaces.Interface {
		return interfaces.FromList([]struct{ Name, URL string }{{ifName, url}})
	}}
	r.svc = &Service{Meta: store, Messages: r.msgs, Call: r.lite.Direct,
		Describe: func(ctx context.Context, iface, channel string) (*xmlrpc.Value, error) {
			return r.lite.Direct(ctx, iface, "getParamsetDescription", xmlrpc.NewString(channel), xmlrpc.NewString("VALUES"))
		},
		Publish:  func(m rpcsub.Message) { r.mu.Lock(); r.events = append(r.events, m); r.mu.Unlock() },
		OnChange: func() { r.mu.Lock(); r.views++; r.mu.Unlock() }}
	r.lite.SetSuppression(r.svc)
	r.msgs.OnChange = func() { r.svc.Reconcile() }
	r.msgs.OnSweep = func(ctx context.Context) { r.svc.Refresh(ctx, []string{ifName}) }
	r.svc.Reload()
	return r
}

func (r *rigT) sweep() { r.msgs.Sweep(context.Background()) }

// published are the events sent to the streams since the last call, as "address key=value".
func (r *rigT) published() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, m := range r.events {
		if !m.ClientsOnly || m.Type != "event" {
			r.t.Fatalf("a message for the streams that is not marked for the clients alone: %+v", m)
		}
		out = append(out, fmt.Sprintf("%s %s=%v", m.Address, m.Key, m.Value))
	}
	r.events = nil
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// rpc is one call through lite-rpc, as a client makes it.
func (r *rigT) rpc(method string, params ...any) (any, error) {
	r.t.Helper()
	c := literpc.Call{Method: method}
	for _, p := range params {
		v, err := xmlrpc.NewValue(p)
		if err != nil {
			r.t.Fatal(err)
		}
		c.Params = append(c.Params, v)
	}
	v, err := r.lite.Forward(context.Background(), r.iface, c)
	if err != nil {
		return nil, err
	}
	return literpc.ToJSON(v), nil
}

func (r *rigT) must(method string, params ...any) any {
	r.t.Helper()
	v, err := r.rpc(method, params...)
	if err != nil {
		r.t.Fatalf("%s%v: %v", method, params, err)
	}
	return v
}

func (r *rigT) direct(method string, params ...any) any {
	r.t.Helper()
	var ps []*xmlrpc.Value
	for _, p := range params {
		v, _ := xmlrpc.NewValue(p)
		ps = append(ps, v)
	}
	v, err := r.lite.Direct(context.Background(), ifName, method, ps...)
	if err != nil {
		r.t.Fatalf("direct %s: %v", method, err)
	}
	return literpc.ToJSON(v)
}

func (r *rigT) rules(device string) string {
	o, err := r.meta.GetObject(ifName + "." + device)
	if err != nil {
		return "no object"
	}
	raw, ok := o.Meta[Namespace]
	if !ok {
		return "none"
	}
	return string(raw)
}

func (r *rigT) entries() string {
	var out []string
	for _, e := range r.svc.Entries() {
		s := e.Address + ":" + e.Channel + ":" + e.Key + " " + e.Mechanism
		if e.UntilClear {
			s += " until_clear"
		}
		switch {
		case e.Active == nil:
			s += " unknown"
		case *e.Active:
			s += " active"
		default:
			s += " inactive"
		}
		if !e.Present {
			s += " absent"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func (r *rigT) visible() string {
	var out []string
	for _, m := range r.msgs.List().Messages {
		if !r.svc.Masked(m.Interface, m.Address+":"+m.Channel, m.Key) {
			out = append(out, m.Address+":"+m.Channel+":"+m.Key)
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func is(t *testing.T, what string, got, want any) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func fault(t *testing.T, err error, code int) {
	t.Helper()
	var f *literpc.Fault
	if !errors.As(err, &f) || f.Code != code {
		t.Fatalf("fault %d expected, got %v", code, err)
	}
}

func ctx() context.Context { return context.Background() }

// A rule on an interface without a suppression of its own: every surface of lite-rpc answers
// the value without the message, while the process, the store and the view keep the real one.
func TestARuleMasksWhatLiteRPCAnswers(t *testing.T) {
	r := newRig(t, false)
	r.fake.set(dev1+":0", map[string]any{"UNREACH": true, "STICKY_UNREACH": true, "LOWBAT": true, "CONFIG_PENDING": false, "ERROR_CODE": 7, "RSSI_DEVICE": -60})
	r.fake.set(dev2+":0", map[string]any{"UNREACH": true, "LOWBAT": false})
	r.sweep()
	is(t, "visible before", r.visible(), dev1+":0:ERROR_CODE "+dev1+":0:LOWBAT "+dev1+":0:STICKY_UNREACH "+dev1+":0:UNREACH "+dev2+":0:UNREACH")

	// suppressed over lite-rpc, as a client does it
	is(t, "the answer", r.must(MethodSuppress, dev1+":0", "UNREACH", true), "")
	is(t, "the rule", r.rules(dev1), `{"suppressed":["0:UNREACH"]}`)
	o, _ := r.meta.GetObject(ifName + "." + dev1)
	is(t, "the object's name, as the pages show a device nobody named", o.Name, "HM-Sec-SC "+dev1)
	// the clients learn the change as from a device: the value without the message, the sticky twin too
	is(t, "published", r.published(), dev1+":0 STICKY_UNREACH=false, "+dev1+":0 UNREACH=false")

	is(t, "getValue", r.must("getValue", dev1+":0", "UNREACH"), false)
	is(t, "getValue of the sticky twin", r.must("getValue", dev1+":0", "STICKY_UNREACH"), false)
	is(t, "getValue of another message", r.must("getValue", dev1+":0", "LOWBAT"), true)
	is(t, "getValue of the other device", r.must("getValue", dev2+":0", "UNREACH"), true)
	ps := r.must("getParamset", dev1+":0", "VALUES").(map[string]any)
	is(t, "getParamset", fmt.Sprint(ps["UNREACH"], ps["STICKY_UNREACH"], ps["LOWBAT"], ps["ERROR_CODE"], ps["RSSI_DEVICE"]), "false false true 7 -60")
	is(t, "getServiceMessages", fmt.Sprint(r.must("getServiceMessages")), fmt.Sprintf("[[%s:0 ERROR_CODE 7] [%s:0 LOWBAT true] [%s:0 UNREACH true]]", dev1, dev1, dev2))

	// inside a multicall, each inner call by itself
	call := func(method string, params ...any) map[string]any {
		return map[string]any{"methodName": method, "params": params}
	}
	multi := r.must("system.multicall", []any{call("getValue", dev1+":0", "UNREACH"), call("getValue", dev2+":0", "UNREACH"), call("getParamset", dev1+":0", "VALUES")}).([]any)
	// (this fake answers the bare values; the wrapped form is literpc's own test)
	is(t, "multicall getValue", fmt.Sprint(multi[0], multi[1]), "false true")
	is(t, "multicall getParamset", multi[2].(map[string]any)["UNREACH"], false)

	// the process itself, the store and the view keep the real state
	is(t, "the process", r.direct("getValue", dev1+":0", "UNREACH"), true)
	is(t, "visible", r.visible(), dev1+":0:ERROR_CODE "+dev1+":0:LOWBAT "+dev2+":0:UNREACH")
	is(t, "entries", r.entries(), dev1+":0:UNREACH rule active")
	is(t, "the list over lite-rpc", fmt.Sprint(r.must(MethodList, dev1+":0")), "[UNREACH]")

	// the streams: the message's event stays away, the value without it and other events pass
	ev := func(key string, v any) rpcsub.Message {
		return rpcsub.Message{Type: "event", Interface: ifName, Address: dev1 + ":0", Key: key, Value: v}
	}
	is(t, "drop", fmt.Sprint(r.svc.Drop(ev("UNREACH", true)), r.svc.Drop(ev("STICKY_UNREACH", true)), r.svc.Drop(ev("UNREACH", false)), r.svc.Drop(ev("LOWBAT", true)),
		r.svc.Drop(rpcsub.Message{Type: "state", Interface: ifName, Address: dev1 + ":0", Key: "UNREACH", Value: true}),
		r.svc.Drop(rpcsub.Message{Type: "interface", Interface: ifName})), "true true false false true false")

	// idempotent
	r.must(MethodSuppress, dev1+":0", "UNREACH", true)
	is(t, "nothing published for a rule that stood", r.published(), "")

	// lifted: the real values come back to the clients
	r.must(MethodSuppress, dev1+":0", "UNREACH", false)
	is(t, "the namespace is gone with its last rule", r.rules(dev1), "none")
	is(t, "published at the lift", r.published(), dev1+":0 STICKY_UNREACH=true, "+dev1+":0 UNREACH=true")
	is(t, "getValue afterwards", r.must("getValue", dev1+":0", "UNREACH"), true)
	r.must(MethodSuppress, dev1+":0", "UNREACH", false)
}

// The two methods where the system answers them: "" is every service parameter of the channel,
// the faults, the system.* methods, an integer parameter's value.
func TestTheTwoMethodsWhereTheProcessHasNone(t *testing.T) {
	r := newRig(t, false)
	r.fake.set(dev1+":0", map[string]any{"UNREACH": false, "ERROR_CODE": 7})
	r.fake.set(dev1+":1", map[string]any{"STATE": true, "ERROR": 2})
	r.sweep()

	methods := fmt.Sprint(r.must("system.listMethods"))
	if !strings.Contains(methods, MethodSuppress) || !strings.Contains(methods, MethodList) {
		t.Fatalf("system.listMethods without the two: %s", methods)
	}
	if h := fmt.Sprint(r.must("system.methodHelp", MethodSuppress)); !strings.Contains(h, "service flag") {
		t.Fatalf("help: %s", h)
	}
	if h := fmt.Sprint(r.must("system.methodHelp", MethodList)); !strings.Contains(h, "suppressed") {
		t.Fatalf("help: %s", h)
	}
	is(t, "signature", fmt.Sprint(r.must("system.methodSignature", MethodSuppress)), "[[string string string boolean]]")
	is(t, "signature", fmt.Sprint(r.must("system.methodSignature", MethodList)), "[[array string]]")
	is(t, "nothing suppressed", fmt.Sprint(r.must(MethodList, dev1+":0")), "[]")
	is(t, "nothing suppressed for an address nobody knows", fmt.Sprint(r.must(MethodList, "NOPE")), "[]")

	_, err := r.rpc(MethodSuppress, dev1, "UNREACH", true)
	fault(t, err, -2) // a device address
	_, err = r.rpc(MethodSuppress, "NOPE:0", "UNREACH", true)
	fault(t, err, -2) // the process's own fault for a channel it does not have
	_, err = r.rpc(MethodSuppress, dev1+":0", "RSSI_DEVICE", true)
	fault(t, err, -5) // no service flag
	_, err = r.rpc(MethodSuppress, dev1+":0", "UNREACH")
	fault(t, err, -1)
	is(t, "nothing written by a refused call", r.rules(dev1), "no object")

	// "" = every service parameter of the channel; the sticky twin goes with its message
	r.must(MethodSuppress, dev1+":0", "", true)
	is(t, "the rules", r.rules(dev1), `{"suppressed":["0:CONFIG_PENDING","0:ERROR_CODE","0:LOWBAT","0:UNREACH"]}`)
	is(t, "the list", fmt.Sprint(r.must(MethodList, dev1+":0")), "[CONFIG_PENDING ERROR_CODE LOWBAT UNREACH]")
	is(t, "an integer parameter reads as 0", r.must("getValue", dev1+":0", "ERROR_CODE"), 0)
	is(t, "published", r.published(), dev1+":0 ERROR_CODE=0")
	// another channel of the device beside it
	r.must(MethodSuppress, dev1+":1", "ERROR", true)
	is(t, "the list of channel 1", fmt.Sprint(r.must(MethodList, dev1+":1")), "[ERROR]")
	ps := r.must("getParamset", dev1+":1", "VALUES").(map[string]any)
	is(t, "channel 1", fmt.Sprint(ps["STATE"], ps["ERROR"]), "true 0")
	// one name out, then the channel as a whole
	r.must(MethodSuppress, dev1+":0", "LOWBAT", false)
	is(t, "the list", fmt.Sprint(r.must(MethodList, dev1+":0")), "[CONFIG_PENDING ERROR_CODE UNREACH]")
	r.must(MethodSuppress, dev1+":0", "", false)
	is(t, "the rules", r.rules(dev1), `{"suppressed":["1:ERROR"]}`)

	// inside a multicall with other calls: taken apart, a fault per inner call
	call := func(method string, params ...any) map[string]any {
		return map[string]any{"methodName": method, "params": params}
	}
	multi := r.must("system.multicall", []any{call(MethodSuppress, dev1+":0", "UNREACH", true), call(MethodList, dev1+":0"), call(MethodSuppress, dev1+":0", "RSSI_DEVICE", true), call("getValue", dev1+":1", "ERROR")}).([]any)
	is(t, "multicall", fmt.Sprint(multi[0], multi[1], multi[3]), "[] [[UNREACH]] [0]")
	is(t, "multicall's fault", multi[2].(map[string]any)["faultCode"], -5)
}

// The whole-device rule, the system API's operations and the view.
func TestSuppressAndUnsuppressByRule(t *testing.T) {
	r := newRig(t, false)
	r.fake.set(dev1+":0", map[string]any{"UNREACH": true, "STICKY_UNREACH": true, "LOWBAT": true, "CONFIG_PENDING": false})
	r.sweep()
	// another consumer's namespace and a name of the user's on the object
	name := "Fenster Bad"
	if _, _, err := r.meta.SetObject(nil, ifName+"."+dev1, meta.ObjectPatch{Name: &name, Meta: map[string]json.RawMessage{"control": json.RawMessage(`{"x":1}`)}}); err != nil {
		t.Fatal(err)
	}

	is(t, "an unknown device", r.svc.Suppress(ctx(), ifName, "NOPE", "0", "UNREACH", false), ErrUnknownDevice)
	is(t, "not a service datapoint", r.svc.Suppress(ctx(), ifName, dev1, "0", "RSSI_DEVICE", false), ErrNotService)
	is(t, "a sticky message alone", r.svc.Suppress(ctx(), ifName, dev1, "0", "STICKY_UNREACH", false), ErrSticky)
	is(t, "until gone, not active", r.svc.Suppress(ctx(), ifName, dev1, "0", "CONFIG_PENDING", true), ErrNotActive)

	is(t, "one message", r.svc.Suppress(ctx(), ifName, dev1, "", "LOWBAT", false), nil)
	is(t, "idempotent", r.svc.Suppress(ctx(), ifName, dev1, "0", "LOWBAT", false), nil)
	is(t, "entries", r.entries(), dev1+":0:LOWBAT rule active")
	is(t, "visible", r.visible(), dev1+":0:STICKY_UNREACH "+dev1+":0:UNREACH")
	o, _ := r.meta.GetObject(ifName + "." + dev1)
	is(t, "the name and the other namespace stay", o.Name+" "+string(o.Meta["control"]), `Fenster Bad {"x":1}`)

	is(t, "the whole device", r.svc.Suppress(ctx(), ifName, dev1, "", All, false), nil)
	is(t, "the rule", r.rules(dev1), `{"suppressed":["*"]}`)
	is(t, "entries", r.entries(), dev1+"::* rule active")
	is(t, "visible", r.visible(), "")
	is(t, "the list under the whole-device rule", fmt.Sprint(r.must(MethodList, dev1+":0")), "[CONFIG_PENDING ERROR_CODE LOWBAT UNREACH]")
	is(t, "a datapoint that is no service message passes", r.svc.Masked(ifName, dev1+":0", "RSSI_DEVICE"), false)
	r.published()

	// one message out of the whole device: the rule becomes the names it stood for
	is(t, "one out", r.svc.Unsuppress(ctx(), ifName, dev1, "0", "UNREACH"), nil)
	is(t, "the rules", r.rules(dev1), `{"suppressed":["0:CONFIG_PENDING","0:ERROR_CODE","0:LOWBAT"]}`)
	is(t, "published", r.published(), dev1+":0 STICKY_UNREACH=true, "+dev1+":0 UNREACH=true")
	is(t, "entries", r.entries(), dev1+":0:CONFIG_PENDING rule inactive, "+dev1+":0:ERROR_CODE rule inactive, "+dev1+":0:LOWBAT rule active")

	is(t, "everything", r.svc.Unsuppress(ctx(), ifName, dev1, "", All), nil)
	is(t, "the namespace is gone, the others stay", r.rules(dev1), "none")
	is(t, "again", r.svc.Unsuppress(ctx(), ifName, dev1, "", All), nil)
	is(t, "a device without an object", r.svc.Unsuppress(ctx(), ifName, dev2, "0", "UNREACH"), nil)
	is(t, "no object made by lifting nothing", r.rules(dev2), "no object")
}

// "Until the message is gone": accepted for an active message, gone with it - by an event, by a
// sweep, never while the interface does not answer - and a sticky message left behind shows again.
func TestUntilClear(t *testing.T) {
	r := newRig(t, false)
	r.fake.set(dev1+":0", map[string]any{"UNREACH": true, "STICKY_UNREACH": true, "LOWBAT": true, "CONFIG_PENDING": true})
	r.fake.set(dev2+":0", map[string]any{"LOWBAT": true})
	r.sweep()
	is(t, "all active ones", r.svc.Suppress(ctx(), ifName, dev1, "", All, true), nil)
	is(t, "the rules: no sticky, no whole device", r.rules(dev1), `{"until_clear":["0:CONFIG_PENDING","0:LOWBAT","0:UNREACH"]}`)
	is(t, "one", r.svc.Suppress(ctx(), ifName, dev2, "0", "LOWBAT", true), nil)
	is(t, "entries", r.entries(), dev1+":0:CONFIG_PENDING rule until_clear active, "+dev1+":0:LOWBAT rule until_clear active, "+dev1+":0:UNREACH rule until_clear active, "+dev2+":0:LOWBAT rule until_clear active")
	is(t, "visible", r.visible(), "")
	r.published()

	// an event clears one: its rule goes, the others stay
	r.msgs.Event(rpcsub.Event{Interface: ifName, Address: dev1 + ":0", Key: "CONFIG_PENDING", Value: false, Time: time.Now()})
	is(t, "the rules", r.rules(dev1), `{"until_clear":["0:LOWBAT","0:UNREACH"]}`)

	// the device answers again: UNREACH goes, and "was unreachable" is news
	r.msgs.Event(rpcsub.Event{Interface: ifName, Address: dev1 + ":0", Key: "UNREACH", Value: false, Time: time.Now()})
	is(t, "the rules", r.rules(dev1), `{"until_clear":["0:LOWBAT"]}`)
	is(t, "visible", r.visible(), dev1+":0:STICKY_UNREACH")
	is(t, "published", r.published(), dev1+":0 STICKY_UNREACH=true")

	// the interface does not answer: nothing is known, the rules stay
	r.fake.mu.Lock()
	r.fake.down = true
	r.fake.mu.Unlock()
	r.sweep()
	is(t, "kept while the interface is down", r.rules(dev1)+r.rules(dev2), `{"until_clear":["0:LOWBAT"]}{"until_clear":["0:LOWBAT"]}`)
	// it answers again and the battery was changed meanwhile: the sweep notices
	r.fake.mu.Lock()
	r.fake.down = false
	r.fake.mu.Unlock()
	r.fake.set(dev1+":0", map[string]any{"UNREACH": false, "STICKY_UNREACH": true, "LOWBAT": false, "CONFIG_PENDING": false})
	r.sweep()
	is(t, "gone at the sweep", r.rules(dev1), "none")
	is(t, "the other device's stays", r.rules(dev2), `{"until_clear":["0:LOWBAT"]}`)

	// after a restart nothing is known before the first sweep the interface answered
	fresh := &servicemsg.Store{Interfaces: r.msgs.Interfaces}
	r.svc.Messages = fresh
	is(t, "before the first sweep", r.svc.Reconcile(), false)
	is(t, "kept", r.rules(dev2), `{"until_clear":["0:LOWBAT"]}`)
	is(t, "a rule of a device not yet known to be there is not called absent", r.entries(), dev2+":0:LOWBAT rule until_clear inactive")
	// a permanent rule replaces the temporary one
	r.svc.Messages = r.msgs
	is(t, "permanent", r.svc.Suppress(ctx(), ifName, dev2, "0", "LOWBAT", false), nil)
	is(t, "the rules", r.rules(dev2), `{"suppressed":["0:LOWBAT"]}`)
	r.fake.set(dev2+":0", map[string]any{"LOWBAT": false})
	r.sweep()
	is(t, "a permanent rule stays without its message", r.entries(), dev2+":0:LOWBAT rule inactive")
}

// The index follows the metadata store: a client's own PATCH, an import, a deleted object.
func TestTheRulesFollowTheMetadataStore(t *testing.T) {
	r := newRig(t, false)
	r.fake.set(dev1+":0", map[string]any{"UNREACH": true})
	r.sweep()
	c, cancel := context.WithCancel(ctx())
	defer cancel()
	go r.svc.Run(c)
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: not within 3 s", what)
			}
		}
	}
	masked := func() bool { return r.svc.Masked(ifName, dev1+":0", "UNREACH") }
	time.Sleep(50 * time.Millisecond) // Run has subscribed
	name := "Fenster"
	patch := func(raw string) {
		if _, _, err := r.meta.SetObject(nil, ifName+"."+dev1, meta.ObjectPatch{Name: &name, Meta: map[string]json.RawMessage{Namespace: json.RawMessage(raw)}}); err != nil {
			t.Fatal(err)
		}
	}
	patch(`{"suppressed":["0:UNREACH","0:UNREACH",""],"until_clear":["*"]}`)
	wait("a raw PATCH", masked)
	is(t, "the view was told", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.views > 0 }(), true)
	patch(`"not the shape"`)
	wait("a value that is not the shape is no rule", func() bool { return !masked() })
	patch(`{"suppressed":["*"]}`)
	wait("the whole device", masked)
	if _, _, err := r.meta.DeleteObject(nil, ifName+"."+dev1); err != nil {
		t.Fatal(err)
	}
	wait("a deleted object", func() bool { return !masked() })
	doc := meta.NewDocument()
	doc.Objects[ifName+"."+dev1] = &meta.Object{Name: "Fenster", Enums: []string{}, Meta: map[string]json.RawMessage{Namespace: json.RawMessage(`{"suppressed":["0:UNREACH"]}`)}}
	// a channel's object and one of another shape carry no rule
	doc.Objects[ifName+"."+dev1+":1"] = &meta.Object{Name: "Kanal", Enums: []string{}, Meta: map[string]json.RawMessage{Namespace: json.RawMessage(`{"suppressed":["*"]}`)}}
	if _, _, err := r.meta.Import(nil, doc, meta.ImportReplace); err != nil {
		t.Fatal(err)
	}
	wait("an import", masked)
	is(t, "a channel's object is no rule", r.svc.Masked(ifName, dev1+":1", "ERROR"), false)

	// a rule for a device that is gone: listed as not present, removable
	patchGone := "GONE000001"
	if _, _, err := r.meta.SetObject(nil, ifName+"."+patchGone, meta.ObjectPatch{Name: &name, Meta: map[string]json.RawMessage{Namespace: json.RawMessage(`{"suppressed":["0:LOWBAT"]}`)}}); err != nil {
		t.Fatal(err)
	}
	wait("the rule of a device that is gone", func() bool { return strings.Contains(r.entries(), patchGone+":0:LOWBAT rule inactive absent") })
	is(t, "removable", r.svc.Unsuppress(ctx(), ifName, patchGone, "0", "LOWBAT"), nil)
	is(t, "removed", strings.Contains(r.entries(), patchGone), false)

	// a revision too large for any subscriber's queue (occulited B-217): the store ends the
	// subscription with a resync, the index is read again and followed on a new subscription
	set := map[string]meta.ObjectPatch{ifName + "." + dev1: {Name: &name, Meta: map[string]json.RawMessage{Namespace: json.RawMessage(`{"suppressed":["0:UNREACH"]}`)}}}
	for i := 0; i < meta.EventRetention+1; i++ {
		set[fmt.Sprintf("%s.FILL%06d:1", ifName, i)] = meta.ObjectPatch{Name: &name}
	}
	if _, _, err := r.meta.Bulk(nil, set, nil); err != nil {
		t.Fatal(err)
	}
	wait("a resync", masked)
	patch(`{}`)
	wait("the new subscription", func() bool { return !masked() })
}

// An interface process with a suppression of its own keeps its permanent ones; the system makes
// the calls one after the other, works around what "" does, and adds a rule for what the process
// does not take.
func TestAnInterfaceWithItsOwnSuppression(t *testing.T) {
	r := newRig(t, true)
	r.fake.set(dev1+":0", map[string]any{"UNREACH": true, "LOWBAT": true, "CONFIG_PENDING": false, "ERROR_CODE": 7})
	r.sweep()
	is(t, "native", func() bool { n, _ := r.svc.Native(ctx(), ifName); return n }(), true)
	is(t, "own", fmt.Sprint(r.svc.Own()), "["+ifName+"]")

	// one message: the process's call, no rule; the system no longer sees the state
	is(t, "one", r.svc.Suppress(ctx(), ifName, dev1, "0", "UNREACH", false), nil)
	is(t, "the call", fmt.Sprint(r.fake.got()), fmt.Sprintf(`[%s:0 "UNREACH" true]`, dev1))
	is(t, "no rule", r.rules(dev1), "no object")
	is(t, "entries", r.entries(), dev1+":0:UNREACH interface unknown")
	r.sweep()
	is(t, "the process hides it from the sweep too", r.visible(), dev1+":0:ERROR_CODE "+dev1+":0:LOWBAT")
	is(t, "lifted", r.svc.Unsuppress(ctx(), ifName, dev1, "0", "UNREACH"), nil)
	is(t, "the call", fmt.Sprint(r.fake.got()), fmt.Sprintf(`[%s:0 "UNREACH" false]`, dev1))
	is(t, "entries", r.entries(), "")

	// until gone is the system's rule here too: the process cannot do it
	r.sweep()
	is(t, "until gone", r.svc.Suppress(ctx(), ifName, dev1, "0", "LOWBAT", true), nil)
	is(t, "no call", fmt.Sprint(r.fake.got()), "[]")
	is(t, "the rule", r.rules(dev1), `{"until_clear":["0:LOWBAT"]}`)
	is(t, "one list for the client", fmt.Sprint(r.must(MethodList, dev1+":0")), "[LOWBAT]")
	is(t, "masked like the process's own", r.must("getValue", dev1+":0", "LOWBAT"), false)
	// one "off" for the client: the forwarded call takes the rule along
	r.must(MethodSuppress, dev1+":0", "LOWBAT", false)
	is(t, "the rule went with the forwarded off", r.rules(dev1), "none")
	r.fake.got()

	// the whole device: "", then by name what "" left out, and a rule for what the process never takes
	is(t, "whole", r.svc.Suppress(ctx(), ifName, dev1, "", All, false), nil)
	is(t, "the calls", fmt.Sprint(r.fake.got()), fmt.Sprintf(`[%s:0 "" true %s:0 "ERROR_CODE" true %s:0 "LOWBAT" true]`, dev1, dev1, dev1))
	is(t, "the rule for the integer parameter", r.rules(dev1), `{"suppressed":["0:ERROR_CODE"]}`)
	is(t, "one entry for the device", r.entries(), dev1+"::* interface unknown")
	is(t, "the list over lite-rpc: the process's and the rule's", fmt.Sprint(r.must(MethodList, dev1+":0")), "[CONFIG_PENDING ERROR_CODE LOWBAT UNREACH]")

	// one message out of a channel suppressed with "": the name alone does not do it
	is(t, "one out", r.svc.Unsuppress(ctx(), ifName, dev1, "0", "UNREACH"), nil)
	is(t, "the calls", fmt.Sprint(r.fake.got()), fmt.Sprintf(`[%s:0 "UNREACH" false %s:0 "" false %s:0 "CONFIG_PENDING" true %s:0 "LOWBAT" true]`, dev1, dev1, dev1, dev1))
	is(t, "entries", r.entries(), dev1+":0:CONFIG_PENDING interface unknown, "+dev1+":0:ERROR_CODE rule active, "+dev1+":0:LOWBAT interface unknown")
	// everything off
	is(t, "all off", r.svc.Unsuppress(ctx(), ifName, dev1, "", All), nil)
	is(t, "the call", fmt.Sprint(r.fake.got()), fmt.Sprintf(`[%s:0 "" false]`, dev1))
	is(t, "entries", r.entries(), "")
	is(t, "the rule too", r.rules(dev1), "none")

	// a client's call is forwarded - after the channel was checked: the process would keep any string
	_, err := r.rpc(MethodSuppress, dev1+":99", "UNREACH", true)
	fault(t, err, -2)
	_, err = r.rpc(MethodSuppress, dev1, "UNREACH", true)
	fault(t, err, -2)
	is(t, "nothing reached the process", fmt.Sprint(r.fake.got()), "[]")
	r.must(MethodSuppress, dev1+":0", "CONFIG_PENDING", true)
	is(t, "forwarded", fmt.Sprint(r.fake.got()), fmt.Sprintf(`[%s:0 "CONFIG_PENDING" true]`, dev1))
	is(t, "the view knows it at once", r.entries(), dev1+":0:CONFIG_PENDING interface unknown")

	// a suppression set past lite-rpc is found by the sweep
	r.direct(MethodSuppress, dev2+":0", "LOWBAT", true)
	r.direct(MethodSuppress, dev1+":0", "CONFIG_PENDING", false)
	is(t, "not yet", r.entries(), dev1+":0:CONFIG_PENDING interface unknown")
	r.sweep()
	is(t, "after the sweep", r.entries(), dev2+":0:LOWBAT interface unknown")
}

// An addon's own interface is left alone.
func TestAnInterfaceThatIsSkipped(t *testing.T) {
	r := newRig(t, false)
	r.svc.Skip = func(string) bool { return true }
	if strings.Contains(fmt.Sprint(r.must("system.listMethods")), MethodSuppress) {
		t.Fatal("the two methods on an interface that is left alone")
	}
	if _, err := r.rpc(MethodList, dev1+":0"); err == nil {
		t.Fatal("answered for an interface that is left alone")
	}
	is(t, "native", func() bool { n, _ := r.svc.Native(ctx(), ifName); return n }(), false)
}

func TestQuiet(t *testing.T) {
	is(t, "quiet", fmt.Sprintf("%v|%v|%v|%v|%v|%v", Quiet(true), Quiet(3), Quiet(int64(3)), Quiet(2.5), Quiet("x"), Quiet(nil)), "false|0|0|0||false")
	var s *Service
	is(t, "a nil service masks nothing", fmt.Sprint(s.Masked("a", "b:0", "c"), s.Drop(rpcsub.Message{Type: "event", Value: true})), "false false")
}
