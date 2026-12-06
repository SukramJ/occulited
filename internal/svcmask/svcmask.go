// Package svcmask is the suppression of service messages (occulited task 224): which messages of
// which device are not to be reported, and the place where that takes effect.
//
// Two mechanisms stand behind one verb. An interface process that offers suppressServiceMessages
// and getSuppressedServiceMessages itself (the HmIP interface does) keeps its permanent
// suppressions: it then reports a value that raises no message to every client, occulited
// included, so nobody knows whether the state persists. Every other interface gets a rule on the
// device's object in the metadata store (the namespace servicemessages), and so does every
// suppression "until the message is gone", which no interface process can do. A rule changes
// nothing on the bus, in the state store or in the service-message store - those keep the real
// value, which is how the rule's message can be shown as suppressed and how an until_clear rule
// ends by itself. The rule takes effect where a value leaves for a lite-rpc client: the answers of
// getValue, getParamset(VALUES) and getServiceMessages, the event streams and the bulk read
// carry the value without the message. A client that talks to an interface process directly
// sees the real value.
//
// lite-rpc offers the two methods on every interface, so a client uses one API: answered here
// where the process has none, forwarded where it has, with the until_clear rules joined in.
package svcmask

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hobbyquaker/occulited/internal/meta"
	"github.com/hobbyquaker/occulited/internal/rpcsub"
	"github.com/hobbyquaker/occulited/internal/servicemsg"
	"github.com/mdzio/go-hmccu/v2/itf/xmlrpc"
)

// Namespace is the rules' key in an object's meta (docs/meta-format.md, Known namespaces).
const Namespace = "servicemessages"

// All is the rule for every service message of a device; only among the permanent rules.
const All = "*"

// The two methods, as the HmIP interface names them.
const (
	MethodSuppress = "suppressServiceMessages"
	MethodList     = "getSuppressedServiceMessages"
)

// Rules is the namespace's value: entries "<channel>:<datapoint>", sorted, no duplicates; "*"
// only in Suppressed. An empty list is left out, an empty namespace is removed.
type Rules struct {
	Suppressed []string `json:"suppressed,omitempty"`
	UntilClear []string `json:"until_clear,omitempty"`
}

func (r Rules) empty() bool { return len(r.Suppressed) == 0 && len(r.UntilClear) == 0 }

func (r Rules) all() bool { return contains(r.Suppressed, All) }

// covers says whether the rules name the datapoint of the channel, the whole-device rule aside.
// A rule on X covers STICKY_X: "was disturbed" is part of "disturbed".
func (r Rules) covers(channel, dp string) bool {
	for _, k := range []string{dp, strings.TrimPrefix(dp, "STICKY_")} {
		e := channel + ":" + k
		if contains(r.Suppressed, e) || contains(r.UntilClear, e) {
			return true
		}
	}
	return false
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// normal is the list sorted, without duplicates and empty entries.
func normal(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range list {
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

func without(list []string, drop ...string) []string {
	var out []string
	for _, e := range list {
		if !contains(drop, e) {
			out = append(out, e)
		}
	}
	return out
}

// MetaStore is the metadata store as the rules need it.
type MetaStore interface {
	Snapshot() *meta.Document
	GetObject(ref string) (*meta.Object, error)
	SetObject(ifMatch *uint64, ref string, p meta.ObjectPatch) (uint64, bool, error)
	Subscribe() chan meta.Event
	Unsubscribe(ch chan meta.Event)
}

// Messages is the service-message store: the real state.
type Messages interface {
	Service(iface, device, channel, dp string) bool
	ServiceKeys(iface, device string) ([]string, bool)
	Device(iface, device string) (typ string, listed bool)
	Listed(iface string) []string
	Answered(iface string) bool
	ActiveOf(iface, device string) []servicemsg.Message
}

// The errors of Suppress and Unsuppress; a fault or an error of the interface process comes back
// as it is.
var (
	ErrUnknownDevice = errors.New("the interface does not list this device")
	ErrNotService    = errors.New("not a service message of this device")
	ErrSticky        = errors.New("a message that stays after its cause is confirmed, not suppressed; suppress the message it belongs to")
	ErrNotActive     = errors.New("the message is not active: only an active message can be suppressed until it is gone")
)

// Service holds the rules' index and the interface processes' own lists.
type Service struct {
	Meta     MetaStore
	Messages Messages
	// Call is one call to an interface process itself, past lite-rpc's mask.
	Call func(ctx context.Context, iface, method string, params ...*xmlrpc.Value) (*xmlrpc.Value, error)
	// Describe is getParamsetDescription(<channel>, VALUES), from the description cache.
	Describe func(ctx context.Context, iface, channel string) (*xmlrpc.Value, error)
	// Publish puts a message on the remote streams alone (rpcsub.Message.ClientsOnly).
	Publish func(rpcsub.Message)
	// OnChange is told when the suppressions changed, for the view's streams (may be nil).
	OnChange func()
	// Skip names an interface that is left alone: an addon's own has no service messages.
	Skip func(iface string) bool
	Log  *slog.Logger

	opMu sync.Mutex // one write of a rule or of an interface's list at a time

	mu     sync.RWMutex
	rules  map[string]Rules               // "<interface>|<device>" -> its rules
	native map[string]bool                // interface -> the process has the two methods
	lists  map[string]map[string][]string // "<interface>|<device>" -> channel -> the process's list
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func devKey(iface, device string) string { return iface + "|" + device }

// splitRef divides "<interface>.<address>" at the last dot: an address has none.
func splitRef(ref string) (iface, address string, ok bool) {
	i := strings.LastIndexByte(ref, '.')
	if i <= 0 || i == len(ref)-1 {
		return "", "", false
	}
	return ref[:i], ref[i+1:], true
}

// SplitChannel divides "00010000000A10:0" into the device and the channel; ok false for a
// device address.
func SplitChannel(addr string) (device, channel string, ok bool) {
	i := strings.LastIndexByte(addr, ':')
	if i <= 0 || i == len(addr)-1 {
		return addr, "", false
	}
	return addr[:i], addr[i+1:], true
}

// parse reads a namespace's value; what is not the documented shape is no rule.
func parse(raw json.RawMessage) Rules {
	var r Rules
	if len(raw) == 0 || json.Unmarshal(raw, &r) != nil {
		return Rules{}
	}
	r.Suppressed, r.UntilClear = normal(r.Suppressed), without(normal(r.UntilClear), All)
	return r
}

// Run reads the rules and follows the metadata store until ctx ends: the endpoint's writes, a
// client's own PATCH, an import and a restore all arrive here.
func (s *Service) Run(ctx context.Context) {
	ch := s.Meta.Subscribe()
	defer func() { s.Meta.Unsubscribe(ch) }()
	s.Reload()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			switch e.Kind {
			case "resync":
				// too slow for a revision (a bulk write of many objects): the store ended the
				// subscription; a new one first, so nothing falls between it and the re-read
				ch = s.Meta.Subscribe()
				s.Reload()
			case "import":
				s.Reload()
			case "object.updated", "object.deleted":
				s.reloadObject(e.Ref)
			}
		}
	}
}

// Reload reads every object's rules.
func (s *Service) Reload() {
	doc := s.Meta.Snapshot()
	next := map[string]Rules{}
	for ref, o := range doc.Objects {
		iface, addr, ok := splitRef(ref)
		if !ok || o == nil || strings.Contains(addr, ":") {
			continue
		}
		if r := parse(o.Meta[Namespace]); !r.empty() {
			next[devKey(iface, addr)] = r
		}
	}
	s.mu.Lock()
	prev := s.rules
	s.rules = next
	s.mu.Unlock()
	changed := false
	seen := map[string]bool{}
	for k, r := range next {
		seen[k] = true
		changed = s.moved(k, prev[k], r) || changed
	}
	for k, r := range prev {
		if !seen[k] {
			changed = s.moved(k, r, Rules{}) || changed
		}
	}
	if changed && s.OnChange != nil {
		s.OnChange()
	}
}

func (s *Service) reloadObject(ref string) {
	iface, addr, ok := splitRef(ref)
	if !ok || strings.Contains(addr, ":") {
		return
	}
	var r Rules
	if o, err := s.Meta.GetObject(ref); err == nil && o != nil {
		r = parse(o.Meta[Namespace])
	}
	k := devKey(iface, addr)
	s.mu.Lock()
	prev := s.rules[k]
	if s.rules == nil {
		s.rules = map[string]Rules{}
	}
	if r.empty() {
		delete(s.rules, k)
	} else {
		s.rules[k] = r
	}
	s.mu.Unlock()
	if s.moved(k, prev, r) && s.OnChange != nil {
		s.OnChange()
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// moved tells the streams' clients what a rule change means for a message that is active now:
// the value without the message when a rule came to cover it, the real one when the rule went -
// as a device would report the change. It says whether the rules differ at all.
func (s *Service) moved(k string, prev, next Rules) bool {
	if equal(prev.Suppressed, next.Suppressed) && equal(prev.UntilClear, next.UntilClear) {
		return false
	}
	if s.Messages == nil || s.Publish == nil {
		return true
	}
	iface, device, _ := strings.Cut(k, "|")
	for _, m := range s.Messages.ActiveOf(iface, device) {
		was, is := s.maskedBy(prev, iface, device, m.Channel, m.Key), s.maskedBy(next, iface, device, m.Channel, m.Key)
		if was == is {
			continue
		}
		v := m.Value
		if is {
			v = Quiet(v)
		}
		s.Publish(rpcsub.Message{Type: "event", Interface: iface, Address: device + ":" + m.Channel, Key: m.Key, Value: v, ClientsOnly: true})
	}
	return true
}

func (s *Service) maskedBy(r Rules, iface, device, channel, dp string) bool {
	if r.empty() {
		return false
	}
	if r.covers(channel, dp) {
		return true
	}
	return r.all() && s.Messages != nil && s.Messages.Service(iface, device, channel, dp)
}

// Masked says whether a rule suppresses the datapoint of the channel ("<device>:<channel>").
func (s *Service) Masked(iface, channelAddr, dp string) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	if len(s.rules) == 0 {
		s.mu.RUnlock()
		return false
	}
	device, channel, ok := SplitChannel(channelAddr)
	r := s.rules[devKey(iface, device)]
	s.mu.RUnlock()
	return ok && s.maskedBy(r, iface, device, channel, dp)
}

// RulesOf are a device's rules.
func (s *Service) RulesOf(iface, device string) Rules {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rules[devKey(iface, device)]
}

// Quiet is the value that raises no message, of the real value's type.
func Quiet(v any) any {
	switch v.(type) {
	case bool:
		return false
	case int:
		return 0
	case int64:
		return int64(0)
	case float64:
		return float64(0)
	case string:
		return ""
	}
	return false
}

// write stores a device's rules: read, change, write under opMu, so two suppressions of one
// device do not lose each other. The object is created for a device nobody named yet, with the
// name the pages show for it - the metadata store keeps no object without one.
func (s *Service) write(iface, device string, change func(Rules) Rules) error {
	ref := iface + "." + device
	var cur Rules
	o, err := s.Meta.GetObject(ref)
	exists := err == nil && o != nil
	if exists {
		cur = parse(o.Meta[Namespace])
	}
	next := change(Rules{Suppressed: append([]string{}, cur.Suppressed...), UntilClear: append([]string{}, cur.UntilClear...)})
	next.Suppressed = normal(next.Suppressed)
	next.UntilClear = without(normal(next.UntilClear), All)
	if next.all() {
		next.Suppressed = []string{All} // the whole device: nothing to name beside it
	}
	next.UntilClear = without(next.UntilClear, next.Suppressed...)
	if next.all() {
		next.UntilClear = nil
	}
	if equal(cur.Suppressed, next.Suppressed) && equal(cur.UntilClear, next.UntilClear) {
		return nil
	}
	p := meta.ObjectPatch{Meta: map[string]json.RawMessage{Namespace: nil}}
	if !next.empty() {
		b, _ := json.Marshal(next)
		p.Meta[Namespace] = b
	}
	if !exists {
		if next.empty() {
			return nil
		}
		name := device
		if s.Messages != nil {
			if typ, ok := s.Messages.Device(iface, device); ok && typ != "" {
				name = typ + " " + device
			}
		}
		p.Name = &name
	}
	if _, _, err := s.Meta.SetObject(nil, ref, p); err != nil {
		return err
	}
	// the index follows through the store's change stream; it is taken at once as well, so the
	// caller's answer already shows the rule
	s.reloadObject(ref)
	return nil
}

// expand replaces the whole-device rule by one entry per service datapoint it stood for - the
// maintenance channel's and the given ones - so a single message can be taken out of it.
func (s *Service) expand(r Rules, iface, device string, more ...string) Rules {
	if !r.all() {
		return r
	}
	r.Suppressed = without(r.Suppressed, All)
	if s.Messages != nil {
		keys, _ := s.Messages.ServiceKeys(iface, device)
		for _, k := range plain(keys) {
			r.Suppressed = append(r.Suppressed, "0:"+k)
		}
	}
	r.Suppressed = append(r.Suppressed, more...)
	return r
}

// plain is the list without the sticky twin of a datapoint it holds: STICKY_X goes with X.
func plain(keys []string) []string {
	var out []string
	for _, k := range keys {
		if base, sticky := strings.CutPrefix(k, "STICKY_"); sticky && contains(keys, base) {
			continue
		}
		out = append(out, k)
	}
	return out
}

// Native says whether the interface process has the two methods itself. It is asked once and
// again at every sweep (Refresh): a process that restarted as another version is noticed then.
func (s *Service) Native(ctx context.Context, iface string) (bool, error) {
	if s.Skip != nil && s.Skip(iface) {
		return false, nil
	}
	s.mu.RLock()
	has, known := s.native[iface]
	s.mu.RUnlock()
	if known {
		return has, nil
	}
	return s.askNative(ctx, iface)
}

func (s *Service) askNative(ctx context.Context, iface string) (bool, error) {
	if s.Call == nil {
		return false, nil
	}
	v, err := s.Call(ctx, iface, "system.listMethods")
	if err != nil {
		return false, err
	}
	names := xmlrpc.Q(v).Strings()
	has := contains(names, MethodSuppress) && contains(names, MethodList)
	s.mu.Lock()
	if s.native == nil {
		s.native = map[string]bool{}
	}
	s.native[iface] = has
	s.mu.Unlock()
	return has, nil
}

// Own are the interfaces whose process keeps suppressions itself, as far as they were asked, sorted.
func (s *Service) Own() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []string{}
	for iface, has := range s.native {
		if has {
			out = append(out, iface)
		}
	}
	sort.Strings(out)
	return out
}

// Refresh asks every interface that keeps suppressions itself for its lists - the maintenance
// channel of every device, and the channels a list was seen on - and drops the until_clear rules
// whose message is gone. The service-message sweep calls it; the lists come from the process's
// memory and cost no airtime.
func (s *Service) Refresh(ctx context.Context, ifaces []string) {
	s.Reload() // the safety net for a change the store's stream did not deliver
	changed := false
	for _, iface := range ifaces {
		if ctx.Err() != nil {
			return
		}
		if s.Skip != nil && s.Skip(iface) {
			continue
		}
		has, err := s.askNative(ctx, iface)
		if err != nil || !has || s.Messages == nil || !s.Messages.Answered(iface) {
			continue
		}
		devices := s.Messages.Listed(iface)
		listed := map[string]bool{}
		for _, d := range devices {
			listed[d] = true
			channels := map[string]bool{"0": true}
			s.mu.RLock()
			for ch := range s.lists[devKey(iface, d)] {
				channels[ch] = true
			}
			s.mu.RUnlock()
			for ch := range channels {
				if ctx.Err() != nil {
					return
				}
				c, err := s.readList(ctx, iface, d, ch)
				if err != nil {
					s.log().Debug("service messages: an interface's list of suppressed messages could not be read", "interface", iface, "address", d+":"+ch, "err", err)
				}
				changed = c || changed
			}
		}
		// a device the interface no longer lists has no list
		s.mu.Lock()
		for k := range s.lists {
			if i, d, _ := strings.Cut(k, "|"); i == iface && !listed[d] {
				delete(s.lists, k)
				changed = true
			}
		}
		s.mu.Unlock()
	}
	changed = s.Reconcile() || changed
	if changed && s.OnChange != nil {
		s.OnChange()
	}
}

// readList asks the process for one channel's list and keeps it; it says whether it differs.
func (s *Service) readList(ctx context.Context, iface, device, channel string) (bool, error) {
	v, err := s.Call(ctx, iface, MethodList, xmlrpc.NewString(device+":"+channel))
	if err != nil {
		return false, err
	}
	names := normal(xmlrpc.Q(v).Strings())
	k := devKey(iface, device)
	s.mu.Lock()
	defer s.mu.Unlock()
	if equal(s.lists[k][channel], names) {
		return false, nil
	}
	if s.lists == nil {
		s.lists = map[string]map[string][]string{}
	}
	if len(names) == 0 {
		delete(s.lists[k], channel)
		if len(s.lists[k]) == 0 {
			delete(s.lists, k)
		}
		return true, nil
	}
	if s.lists[k] == nil {
		s.lists[k] = map[string][]string{}
	}
	s.lists[k][channel] = names
	return true, nil
}

func (s *Service) listOf(iface, device, channel string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string{}, s.lists[devKey(iface, device)][channel]...)
}

// Reconcile drops every until_clear rule whose message the store knows to be gone: the interface
// answered the last sweep and the datapoint is not active. While the interface is down, or before
// the first sweep after a start, nothing is known and the rule stays. It says whether a rule went.
func (s *Service) Reconcile() bool {
	if s.Messages == nil {
		return false
	}
	type gone struct {
		iface, device string
		entries       []string
	}
	var list []gone
	s.mu.RLock()
	for k, r := range s.rules {
		if len(r.UntilClear) == 0 {
			continue
		}
		iface, device, _ := strings.Cut(k, "|")
		if !s.Messages.Answered(iface) {
			continue
		}
		active := map[string]bool{}
		for _, m := range s.Messages.ActiveOf(iface, device) {
			active[m.Channel+":"+m.Key] = true
		}
		var drop []string
		for _, e := range r.UntilClear {
			if !active[e] {
				drop = append(drop, e)
			}
		}
		if len(drop) > 0 {
			list = append(list, gone{iface, device, drop})
		}
	}
	s.mu.RUnlock()
	if len(list) == 0 {
		return false
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	for _, g := range list {
		err := s.write(g.iface, g.device, func(r Rules) Rules {
			r.UntilClear = without(r.UntilClear, g.entries...)
			return r
		})
		if err != nil {
			s.log().Warn("service messages: a suppression whose message is gone could not be removed", "interface", g.iface, "address", g.device, "err", err)
			continue
		}
		s.log().Info("service messages: the message is gone, its suppression with it", "interface", g.iface, "address", g.device, "messages", strings.Join(g.entries, " "))
	}
	return true
}

// Mechanisms, as the view names them.
const (
	MechanismInterface = "interface"
	MechanismRule      = "rule"
)

// Suppress is the system API's: one message of a device (channel and key) or all of them (key
// "*"), permanently or until the message is gone. A permanent suppression goes to the interface
// process where it keeps its own, to a rule elsewhere - and to a rule for a message the process
// turns out not to suppress (it takes only some of its service datapoints).
func (s *Service) Suppress(ctx context.Context, iface, device, channel, key string, untilClear bool) error {
	listed := false
	if s.Messages != nil {
		_, listed = s.Messages.Device(iface, device)
	}
	if !listed {
		return ErrUnknownDevice
	}
	whole := key == All
	if !whole {
		if channel == "" {
			channel = "0"
		}
		if strings.HasPrefix(key, "STICKY_") {
			return ErrSticky
		}
		if key == "" || strings.ContainsAny(key, ":*") || strings.ContainsAny(channel, ":*") || !s.Messages.Service(iface, device, channel, key) {
			return ErrNotService
		}
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if untilClear {
		var entries []string
		for _, m := range s.Messages.ActiveOf(iface, device) {
			if strings.HasPrefix(m.Key, "STICKY_") {
				continue
			}
			if whole || (m.Channel == channel && m.Key == key) {
				entries = append(entries, m.Channel+":"+m.Key)
			}
		}
		if len(entries) == 0 {
			return ErrNotActive
		}
		return s.write(iface, device, func(r Rules) Rules {
			for _, e := range entries {
				if !r.all() && !contains(r.Suppressed, e) {
					r.UntilClear = append(r.UntilClear, e)
				}
			}
			return r
		})
	}
	native, err := s.Native(ctx, iface)
	if err != nil {
		return err
	}
	if !native {
		return s.write(iface, device, func(r Rules) Rules {
			if whole {
				return Rules{Suppressed: []string{All}}
			}
			r.Suppressed = append(r.Suppressed, channel+":"+key)
			r.UntilClear = without(r.UntilClear, channel+":"+key)
			return r
		})
	}
	// the interface's own: one call after the other - every call rewrites its data file
	want := []string{key}
	if whole {
		channel = "0"
		if _, err := s.Call(ctx, iface, MethodSuppress, xmlrpc.NewString(device+":0"), xmlrpc.NewString(""), xmlrpc.NewBool(true)); err != nil {
			return err
		}
		keys, _ := s.Messages.ServiceKeys(iface, device)
		want = plain(keys)
	}
	if _, err := s.readList(ctx, iface, device, channel); err != nil {
		return err
	}
	for _, k := range want {
		if contains(s.listOf(iface, device, channel), k) {
			continue
		}
		if _, err := s.Call(ctx, iface, MethodSuppress, xmlrpc.NewString(device+":"+channel), xmlrpc.NewString(k), xmlrpc.NewBool(true)); err != nil {
			return err
		}
	}
	if _, err := s.readList(ctx, iface, device, channel); err != nil {
		return err
	}
	// what the process did not take gets a rule, and a rule the process now covers goes
	have := s.listOf(iface, device, channel)
	err = s.write(iface, device, func(r Rules) Rules {
		for _, k := range want {
			e := channel + ":" + k
			r.UntilClear = without(r.UntilClear, e)
			if contains(have, k) {
				r.Suppressed = without(r.Suppressed, e)
			} else {
				r.Suppressed = append(r.Suppressed, e)
			}
		}
		return r
	})
	if s.OnChange != nil {
		s.OnChange()
	}
	return err
}

// Unsuppress lifts what Suppress set, whichever mechanism holds it: a rule is removed, the
// interface's own suppression switched off. A device that is gone can still be cleared of its
// rules.
func (s *Service) Unsuppress(ctx context.Context, iface, device, channel, key string) error {
	whole := key == All
	if !whole {
		if channel == "" {
			channel = "0"
		}
		if key == "" || strings.ContainsAny(key, ":*") || strings.ContainsAny(channel, ":*") {
			return ErrNotService
		}
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	native := false
	if s.Messages != nil {
		if _, listed := s.Messages.Device(iface, device); listed {
			var err error
			if native, err = s.Native(ctx, iface); err != nil {
				return err
			}
		}
	}
	if native {
		if err := s.liftNative(ctx, iface, device, channel, key); err != nil {
			return err
		}
	}
	entry := channel + ":" + key
	err := s.write(iface, device, func(r Rules) Rules {
		if whole {
			return Rules{}
		}
		r = s.expand(r, iface, device)
		r.Suppressed, r.UntilClear = without(r.Suppressed, entry), without(r.UntilClear, entry)
		return r
	})
	if native && s.OnChange != nil {
		s.OnChange()
	}
	return err
}

// liftNative switches the interface's own suppression off. A name alone does not take a message
// out of a channel suppressed as a whole (the process keeps "all" apart from the names): when the
// name is still listed afterwards, the whole channel is cleared and the others are set again by
// name.
func (s *Service) liftNative(ctx context.Context, iface, device, channel, key string) error {
	off := func(ch, name string) error {
		_, err := s.Call(ctx, iface, MethodSuppress, xmlrpc.NewString(device+":"+ch), xmlrpc.NewString(name), xmlrpc.NewBool(false))
		return err
	}
	if key == All {
		s.mu.RLock()
		channels := []string{"0"}
		for ch := range s.lists[devKey(iface, device)] {
			if ch != "0" {
				channels = append(channels, ch)
			}
		}
		s.mu.RUnlock()
		sort.Strings(channels)
		for _, ch := range channels {
			if err := off(ch, ""); err != nil {
				return err
			}
			if _, err := s.readList(ctx, iface, device, ch); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := s.readList(ctx, iface, device, channel); err != nil {
		return err
	}
	before := s.listOf(iface, device, channel)
	if !contains(before, key) {
		return nil
	}
	if err := off(channel, key); err != nil {
		return err
	}
	if _, err := s.readList(ctx, iface, device, channel); err != nil {
		return err
	}
	if !contains(s.listOf(iface, device, channel), key) {
		return nil
	}
	if err := off(channel, ""); err != nil {
		return err
	}
	for _, k := range without(before, key) {
		if _, err := s.Call(ctx, iface, MethodSuppress, xmlrpc.NewString(device+":"+channel), xmlrpc.NewString(k), xmlrpc.NewBool(true)); err != nil {
			return err
		}
	}
	_, err := s.readList(ctx, iface, device, channel)
	return err
}

// Entry is one suppression as the view lists it.
type Entry struct {
	Interface string `json:"interface"`
	Address   string `json:"address"`
	// Channel is "" for the whole device (Key "*")
	Channel    string `json:"channel"`
	Key        string `json:"key"`
	Mechanism  string `json:"mechanism"`
	UntilClear bool   `json:"until_clear"`
	// Active is whether the message is pending: known for a rule, null for the interface's own
	// suppression - the process reports the state to nobody
	Active *bool      `json:"active"`
	Since  *time.Time `json:"since,omitempty"`
	Seen   string     `json:"seen,omitempty"`
	Value  any        `json:"value,omitempty"`
	Type   string     `json:"type,omitempty"`
	// Present is false for a device the interface no longer lists
	Present bool `json:"present"`
}

// Entries lists every suppression of either mechanism, by interface, device, channel and key. An
// interface's own list that, with the device's rules, covers every service datapoint of the
// maintenance channel is one entry for the whole device.
func (s *Service) Entries() []Entry {
	s.mu.RLock()
	rules := make(map[string]Rules, len(s.rules))
	for k, r := range s.rules {
		rules[k] = r
	}
	lists := make(map[string]map[string][]string, len(s.lists))
	for k, l := range s.lists {
		c := map[string][]string{}
		for ch, names := range l {
			c[ch] = append([]string{}, names...)
		}
		lists[k] = c
	}
	s.mu.RUnlock()
	keys := map[string]bool{}
	for k := range rules {
		keys[k] = true
	}
	for k := range lists {
		keys[k] = true
	}
	out := []Entry{}
	for k := range keys {
		iface, device, _ := strings.Cut(k, "|")
		typ, listed := "", true
		var active []servicemsg.Message
		if s.Messages != nil {
			typ, listed = s.Messages.Device(iface, device)
			if !listed && !s.Messages.Answered(iface) {
				listed = true // not known: the interface has not answered a sweep yet
			}
			active = s.Messages.ActiveOf(iface, device)
		}
		base := Entry{Interface: iface, Address: device, Type: typ, Present: listed}
		state := func(e *Entry, match func(servicemsg.Message) bool) {
			is := false
			for _, m := range active {
				if !match(m) {
					continue
				}
				if !is || !strings.HasPrefix(m.Key, "STICKY_") {
					since := m.Since
					e.Since, e.Seen, e.Value = &since, m.Seen, m.Value
				}
				is = true
			}
			e.Active = &is
		}
		r := rules[k]
		ownAll := false
		if own := lists[k]["0"]; len(own) > 0 && s.Messages != nil {
			if want, ok := s.Messages.ServiceKeys(iface, device); ok && len(want) > 0 {
				ownAll = true
				for _, name := range plain(want) {
					if !contains(own, name) && !contains(r.Suppressed, "0:"+name) && !r.all() {
						ownAll = false
						break
					}
				}
			}
		}
		if ownAll {
			e := base
			e.Key, e.Mechanism = All, MechanismInterface
			out = append(out, e)
		}
		for ch, names := range lists[k] {
			if ownAll && ch == "0" {
				continue
			}
			for _, name := range names {
				e := base
				e.Channel, e.Key, e.Mechanism = ch, name, MechanismInterface
				out = append(out, e)
			}
		}
		for _, entry := range r.Suppressed {
			e := base
			e.Mechanism = MechanismRule
			if entry == All {
				if ownAll {
					continue
				}
				e.Key = All
				state(&e, func(m servicemsg.Message) bool { return true })
			} else {
				ch, name, ok := strings.Cut(entry, ":")
				if !ok || (ownAll && ch == "0") {
					continue
				}
				e.Channel, e.Key = ch, name
				state(&e, func(m servicemsg.Message) bool {
					return m.Channel == ch && strings.TrimPrefix(m.Key, "STICKY_") == name
				})
			}
			out = append(out, e)
		}
		for _, entry := range r.UntilClear {
			ch, name, ok := strings.Cut(entry, ":")
			if !ok {
				continue
			}
			e := base
			e.Channel, e.Key, e.Mechanism, e.UntilClear = ch, name, MechanismRule, true
			state(&e, func(m servicemsg.Message) bool {
				return m.Channel == ch && strings.TrimPrefix(m.Key, "STICKY_") == name
			})
			out = append(out, e)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		x, y := out[a], out[b]
		if x.Interface != y.Interface {
			return x.Interface < y.Interface
		}
		if x.Address != y.Address {
			return x.Address < y.Address
		}
		if x.Channel != y.Channel {
			return x.Channel < y.Channel
		}
		if x.Key != y.Key {
			return x.Key < y.Key
		}
		return x.Mechanism < y.Mechanism
	})
	return out
}
