package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hobbyquaker/occulited/internal/auth"
	"github.com/hobbyquaker/occulited/internal/devstate"
	"github.com/hobbyquaker/occulited/internal/literpc"
	"github.com/hobbyquaker/occulited/internal/meta"
	"github.com/hobbyquaker/occulited/internal/rpcsub"
	"github.com/hobbyquaker/occulited/internal/servicemsg"
	"github.com/hobbyquaker/occulited/internal/svcmask"
	"github.com/mdzio/go-hmccu/v2/itf/xmlrpc"
)

// listedStore is a service-message store whose devices count as listed without a sweep.
type listedStore struct {
	*servicemsg.Store
	gone map[string]bool
}

func (l listedStore) Device(iface, device string) (string, bool) {
	return "HM-Sec-SC", !l.gone[device]
}
func (l listedStore) Answered(string) bool { return true }
func (l listedStore) ServiceKeys(string, string) ([]string, bool) {
	return []string{"CONFIG_PENDING", "LOWBAT", "STICKY_UNREACH", "UNREACH"}, true
}

// occulited task 224: the view with its suppressed list, the two routes, their scope and errors.
func TestServiceMessageSuppression(t *testing.T) {
	store := &servicemsg.Store{}
	mstore, err := meta.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	name := "Fenster Bad"
	if _, _, err := mstore.SetObject(nil, "BidCos-RF.DEV0000001", meta.ObjectPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	svc := &svcmask.Service{Meta: mstore, Messages: listedStore{Store: store, gone: map[string]bool{"GONE000001": true}}, OnChange: ServiceMessageWatchers.Changed,
		Call: func(context.Context, string, string, ...*xmlrpc.Value) (*xmlrpc.Value, error) {
			return &xmlrpc.Value{Array: &xmlrpc.Array{}}, nil // system.listMethods: nothing of its own
		}}
	svc.Reload()
	state := &devstate.Store{}
	mux := http.NewServeMux()
	api := &SystemAPI{Root: fakeRoot(t), ServiceMessages: store, Suppressions: svc, State: state, Names: func(ref string) (string, []string, bool) {
		o, err := mstore.GetObject(ref)
		if err != nil {
			return "", nil, false
		}
		return o.Name, o.Enums, true
	}, DeviceImage: func(typ string) string { return "/img/" + typ + ".png" }}
	api.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	for _, pattern := range []string{"POST /api/system/v1/service-messages/suppress", "POST /api/system/v1/service-messages/unsuppress"} {
		if got := fmt.Sprint(routeScopes[pattern]); got != fmt.Sprint([]auth.Scope{auth.ScopeRPCConfigure}) {
			t.Fatalf("%s needs %s", pattern, got)
		}
	}
	for _, level := range []auth.Level{auth.LevelRead, auth.LevelOperate} {
		if auth.LevelScopes(level).Has(auth.ScopeRPCConfigure) {
			t.Fatalf("level %s may suppress", level)
		}
	}
	if !auth.LevelScopes(auth.LevelConfigure).Has(auth.ScopeRPCConfigure) || !auth.LevelScopes(auth.LevelAdminister).Has(auth.ScopeRPCConfigure) {
		t.Fatal("configure and administer may suppress")
	}

	at := time.Unix(1000, 0)
	for _, e := range []rpcsub.Event{
		{Interface: "BidCos-RF", Address: "DEV0000001:0", Key: "UNREACH", Value: true, Time: at},
		{Interface: "BidCos-RF", Address: "DEV0000001:0", Key: "STICKY_UNREACH", Value: true, Time: at},
		{Interface: "BidCos-RF", Address: "DEV0000001:0", Key: "LOWBAT", Value: true, Time: at},
		{Interface: "BidCos-RF", Address: "DEV0000002:0", Key: "LOWBAT", Value: true, Time: at},
	} {
		store.Event(e)
	}
	view := func() (count, suppressed float64, visible, entries string) {
		t.Helper()
		st, out, raw := do(t, srv, "GET", "/api/system/v1/service-messages", "", nil)
		if st != 200 {
			t.Fatalf("view: %d %s", st, raw)
		}
		for _, m := range out["messages"].([]any) {
			x := m.(map[string]any)
			visible += fmt.Sprint(x["address"], ":", x["key"], " ")
		}
		for _, m := range out["suppressed"].([]any) {
			x := m.(map[string]any)
			entries += fmt.Sprint(x["address"], ":", x["channel"], ":", x["key"], " ", x["mechanism"], " until=", x["until_clear"], " active=", x["active"], " present=", x["present"], " name=", x["name"], " image=", x["image"], "; ")
		}
		return out["count"].(float64), out["suppressed_count"].(float64), visible, entries
	}
	if c, s, v, e := view(); c != 4 || s != 0 || e != "" {
		t.Fatalf("before: %v %v %q %q", c, s, v, e)
	}
	post := func(path, body string) (int, map[string]any) {
		t.Helper()
		st, out, _ := do(t, srv, "POST", "/api/system/v1/service-messages/"+path, body, nil)
		return st, out
	}
	// one message: it leaves messages and count (its sticky twin with it) and is listed as suppressed
	st, out := post("suppress", `{"interface":"BidCos-RF","address":"DEV0000001","key":"UNREACH"}`)
	if st != 200 || out["count"] != 2.0 || out["suppressed_count"] != 1.0 {
		t.Fatalf("suppress: %d %v", st, out)
	}
	if c, s, v, e := view(); c != 2 || s != 1 || v != "DEV0000001:LOWBAT DEV0000002:LOWBAT " ||
		e != "DEV0000001:0:UNREACH rule until=false active=true present=true name=Fenster Bad image=/img/HM-Sec-SC.png; " {
		t.Fatalf("after: %v %v %q %q", c, s, v, e)
	}
	// until gone, for a device nobody named: the object is made with the name the pages show
	if st, out = post("suppress", `{"interface":"BidCos-RF","address":"DEV0000002","channel":"0","key":"LOWBAT","until_clear":true}`); st != 200 || out["suppressed_count"] != 2.0 {
		t.Fatalf("until gone: %d %v", st, out)
	}
	if o, err := mstore.GetObject("BidCos-RF.DEV0000002"); err != nil || o.Name != "HM-Sec-SC DEV0000002" || string(o.Meta[svcmask.Namespace]) != `{"until_clear":["0:LOWBAT"]}` {
		t.Fatalf("the object: %+v %v", o, err)
	}
	// the bulk read carries the value without the message
	state.Reconcile("BidCos-RF", "DEV0000001:0", map[string]any{"UNREACH": true, "LOWBAT": true}, at, nil)
	stt, sout, raw := do(t, srv, "GET", "/api/rpc/v1/state?address=DEV0000001", "", nil)
	if stt == 200 {
		got := map[string]any{}
		for _, e := range sout["entries"].([]any) {
			x := e.(map[string]any)
			got[x["datapoint"].(string)] = x["value"]
		}
		if got["UNREACH"] != false || got["LOWBAT"] != true {
			t.Fatalf("state: %v", got)
		}
	} else if stt != 501 && stt != 401 && stt != 403 {
		t.Fatalf("state: %d %s", stt, raw)
	}
	entries := []devstate.Entry{{Interface: "BidCos-RF", Address: "DEV0000001:0", Datapoint: "UNREACH", Value: true}, {Interface: "BidCos-RF", Address: "DEV0000001:0", Datapoint: "LOWBAT", Value: true},
		{Interface: "BidCos-RF", Address: "DEV0000001:0", Datapoint: "STICKY_UNREACH", Value: true}, {Interface: "BidCos-RF", Address: "DEV0000001:0", Datapoint: "UNREACH", Value: false}}
	api.maskState(entries)
	if got := fmt.Sprint(entries[0].Value, entries[1].Value, entries[2].Value, entries[3].Value); got != "false true false false" {
		t.Fatalf("maskState: %s", got)
	}
	(&SystemAPI{}).maskState(entries)

	// the errors
	for _, c := range []struct {
		path, body string
		status     int
		code       string
	}{
		{"suppress", `{"interface":"BidCos-RF","address":"GONE000001","key":"UNREACH"}`, 404, "unknown-device"},
		{"suppress", `{"interface":"BidCos-RF","address":"DEV0000001","key":"RSSI_DEVICE"}`, 400, "not-a-service-message"},
		{"suppress", `{"interface":"BidCos-RF","address":"DEV0000001","key":"STICKY_UNREACH"}`, 400, "not-a-service-message"},
		{"suppress", `{"interface":"BidCos-RF","address":"DEV0000001","key":"CONFIG_PENDING","until_clear":true}`, 409, "not-active"},
		{"suppress", `{"interface":"BidCos-RF","address":"DEV0000001:0","key":"UNREACH"}`, 400, "bad-request"},
		{"suppress", `{"interface":"BidCos-RF","key":"UNREACH"}`, 400, "bad-request"},
		{"unsuppress", `not json`, 400, "bad-request"},
	} {
		if st, out := post(c.path, c.body); st != c.status || out["error"] != c.code {
			t.Errorf("%s %s: %d %v, want %d %s", c.path, c.body, st, out, c.status, c.code)
		}
	}
	// lifted; idempotent; a device that is gone can still be cleared
	if st, out = post("unsuppress", `{"interface":"BidCos-RF","address":"DEV0000001","key":"UNREACH"}`); st != 200 || out["count"] != 3.0 || out["suppressed_count"] != 1.0 {
		t.Fatalf("unsuppress: %d %v", st, out)
	}
	if st, _ = post("unsuppress", `{"interface":"BidCos-RF","address":"DEV0000001","key":"UNREACH"}`); st != 200 {
		t.Fatalf("unsuppress again: %d", st)
	}
	if st, _ = post("unsuppress", `{"interface":"BidCos-RF","address":"GONE000001","key":"*"}`); st != 200 {
		t.Fatalf("unsuppress of a device that is gone: %d", st)
	}
	// a rule on an orphaned object is listed as not present
	raw2, _ := json.Marshal(svcmask.Rules{Suppressed: []string{"*"}})
	if _, _, err := mstore.SetObject(nil, "BidCos-RF.GONE000001", meta.ObjectPatch{Name: &name, Meta: map[string]json.RawMessage{svcmask.Namespace: raw2}}); err != nil {
		t.Fatal(err)
	}
	svc.Reload()
	if _, _, _, e := view(); e != "DEV0000002:0:LOWBAT rule until=true active=true present=true name=HM-Sec-SC DEV0000002 image=/img/HM-Sec-SC.png; GONE000001::* rule until=false active=false present=false name=Fenster Bad image=/img/HM-Sec-SC.png; " {
		t.Fatalf("with an absent device: %q", e)
	}

	// without the suppression: the view has an empty list, the routes say unsupported
	mux2 := http.NewServeMux()
	(&SystemAPI{Root: fakeRoot(t), ServiceMessages: store}).Register(mux2)
	srv2 := httptest.NewServer(mux2)
	t.Cleanup(srv2.Close)
	if st, out, _ := do(t, srv2, "GET", "/api/system/v1/service-messages", "", nil); st != 200 || out["suppressed_count"] != 0.0 || len(out["suppressed"].([]any)) != 0 {
		t.Fatalf("without: %d %v", st, out)
	}
	if st, _, _ := do(t, srv2, "POST", "/api/system/v1/service-messages/suppress", `{}`, nil); st != 501 {
		t.Fatalf("without: %d", st)
	}
}

// The interface process's fault and a process that does not answer come back as such.
type failingSuppressions struct{ err error }

func (f failingSuppressions) Masked(string, string, string) bool { return false }
func (f failingSuppressions) Entries() []svcmask.Entry           { return nil }
func (f failingSuppressions) Own() []string                      { return []string{"HmIP-RF"} }
func (f failingSuppressions) Suppress(context.Context, string, string, string, string, bool) error {
	return f.err
}
func (f failingSuppressions) Unsuppress(context.Context, string, string, string, string) error {
	return f.err
}

func TestServiceMessageSuppressionErrorsOfTheInterface(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&literpc.Fault{Code: -2, Message: "Invalid device"}, 502, "interface-fault"},
		{fmt.Errorf("%w: HmIP-RF", literpc.ErrDown), 503, "down"},
		{fmt.Errorf("something else"), 500, ""},
	} {
		mux := http.NewServeMux()
		(&SystemAPI{Root: fakeRoot(t), ServiceMessages: &servicemsg.Store{}, Suppressions: failingSuppressions{c.err}}).Register(mux)
		srv := httptest.NewServer(mux)
		st, out, _ := do(t, srv, "POST", "/api/system/v1/service-messages/unsuppress", `{"interface":"HmIP-RF","address":"DEV0000001","key":"UNREACH"}`, nil)
		if _, view, _ := do(t, srv, "GET", "/api/system/v1/service-messages", "", nil); fmt.Sprint(view["own_suppression"]) != "[HmIP-RF]" {
			t.Errorf("own_suppression: %v", view["own_suppression"])
		}
		srv.Close()
		if st != c.status || (c.code != "" && out["error"] != c.code) {
			t.Errorf("%v: %d %v", c.err, st, out)
		}
	}
}
