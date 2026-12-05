package svcmask

import (
	"context"
	"strings"

	"github.com/hobbyquaker/occulited/internal/literpc"
	"github.com/hobbyquaker/occulited/internal/rpcsub"
	"github.com/hobbyquaker/occulited/internal/servicemsg"
	"github.com/mdzio/go-hmccu/v2/itf/xmlrpc"
)

// lite-rpc's side (literpc.Suppression): the two methods on every interface, and the mask on what
// leaves for a client.

// The help and the signatures lite-rpc answers for the two methods, on every interface: the
// HmIP interface has neither.
const (
	helpSuppress = "suppressServiceMessages(channelAddress, parameter, suppress): suppresses (true) or reports again (false) a service message of a channel. parameter is a parameter of the channel's VALUES with the service flag, or \"\" for all of them. Answered by the interface process where it has the method, by the system elsewhere: a suppressed message's datapoint then reads as the value without the message through this API, on the event streams too. A parameter without the service flag is refused where the system answers."
	helpList     = "getSuppressedServiceMessages(channelAddress): the names of the channel's parameters whose service message is suppressed, the ones suppressed until the message is gone included."
)

// IsMethod says whether lite-rpc may answer the call itself: the two methods, and the system.*
// methods that describe them. A multicall that holds one is taken apart.
func (s *Service) IsMethod(c literpc.Call) bool {
	switch c.Method {
	case MethodSuppress, MethodList, "system.listMethods":
		return true
	case "system.methodHelp", "system.methodSignature":
		name := param(c, 0)
		return name == MethodSuppress || name == MethodList
	}
	return false
}

func param(c literpc.Call, i int) string {
	if i >= len(c.Params) || c.Params[i] == nil {
		return ""
	}
	q := xmlrpc.Q(c.Params[i])
	v := q.String()
	if q.Err() != nil {
		return ""
	}
	return v
}

// Handle answers a call of IsMethod, with send as the way to the interface process. handled is
// false for an interface that is left alone (an addon's own).
func (s *Service) Handle(ctx context.Context, iface string, c literpc.Call, send func(literpc.Call) (*xmlrpc.Value, error)) (v *xmlrpc.Value, handled bool, err error) {
	if s == nil || (s.Skip != nil && s.Skip(iface)) {
		return nil, false, nil
	}
	switch c.Method {
	case "system.listMethods":
		v, err = send(c)
		if err != nil || v == nil || v.Array == nil {
			return v, true, err
		}
		names := xmlrpc.Q(v).Strings()
		out := &xmlrpc.Value{Array: &xmlrpc.Array{Data: append([]*xmlrpc.Value{}, v.Array.Data...)}}
		for _, m := range []string{MethodList, MethodSuppress} {
			if !contains(names, m) {
				out.Array.Data = append(out.Array.Data, xmlrpc.NewString(m))
			}
		}
		return out, true, nil
	case "system.methodHelp":
		if param(c, 0) == MethodSuppress {
			return xmlrpc.NewString(helpSuppress), true, nil
		}
		return xmlrpc.NewString(helpList), true, nil
	case "system.methodSignature":
		sig := []string{"array", "string"}
		if param(c, 0) == MethodSuppress {
			sig = []string{"string", "string", "string", "boolean"}
		}
		return &xmlrpc.Value{Array: &xmlrpc.Array{Data: []*xmlrpc.Value{xmlrpc.NewStrings(sig)}}}, true, nil
	}
	native, err := s.Native(ctx, iface)
	if err != nil {
		return nil, true, err
	}
	switch c.Method {
	case MethodList:
		v, err = s.rpcList(ctx, iface, native, c, send)
	case MethodSuppress:
		v, err = s.rpcSuppress(ctx, iface, native, c, send)
	}
	return v, true, err
}

// rpcList is getSuppressedServiceMessages: the rules' names for the channel - under the
// whole-device rule every service parameter of the channel - joined with the interface's own.
// An address nothing is suppressed for answers an empty list, as the HmIP interface does.
func (s *Service) rpcList(ctx context.Context, iface string, native bool, c literpc.Call, send func(literpc.Call) (*xmlrpc.Value, error)) (*xmlrpc.Value, error) {
	var names []string
	if native {
		v, err := send(c)
		if err != nil {
			return nil, err
		}
		names = xmlrpc.Q(v).Strings()
	}
	device, channel, ok := SplitChannel(param(c, 0))
	if ok {
		r := s.RulesOf(iface, device)
		for _, list := range [][]string{r.Suppressed, r.UntilClear} {
			for _, e := range list {
				if ch, name, cut := strings.Cut(e, ":"); cut && ch == channel {
					names = append(names, name)
				}
			}
		}
		if r.all() {
			if svc, _, err := s.serviceParams(ctx, iface, device+":"+channel); err == nil {
				names = append(names, plain(svc)...)
			}
		}
	}
	return xmlrpc.NewStrings(normal(names)), nil
}

// serviceParams are the names of a channel's VALUES parameters with the service flag, and
// every name of the description.
func (s *Service) serviceParams(ctx context.Context, iface, channel string) (service, all []string, err error) {
	if s.Describe == nil {
		return nil, nil, &literpc.Fault{Code: -1, Message: "no paramset descriptions"}
	}
	v, err := s.Describe(ctx, iface, channel)
	if err != nil {
		return nil, nil, err
	}
	for name, p := range xmlrpc.Q(v).Map() {
		all = append(all, name)
		if p.TryKey("FLAGS").Int()&8 != 0 {
			service = append(service, name)
		}
	}
	return normal(service), normal(all), nil
}

// rpcSuppress is suppressServiceMessages. The HmIP interface checks nothing and keeps whatever
// address it is given, so the channel is checked here before the call is forwarded; an unknown
// device is its fault -2. Where the system answers, the rule is written for a parameter with the
// service flag ("" = every one of the channel) and a parameter without it is refused with -5 -
// the interface processes' "Unknown parameter". The answer is the empty string, as the HmIP
// interface's.
func (s *Service) rpcSuppress(ctx context.Context, iface string, native bool, c literpc.Call, send func(literpc.Call) (*xmlrpc.Value, error)) (*xmlrpc.Value, error) {
	if len(c.Params) != 3 || c.Params[2] == nil {
		return nil, &literpc.Fault{Code: -1, Message: MethodSuppress + " expects (channelAddress, parameter, suppress)"}
	}
	addr, name := param(c, 0), param(c, 1)
	on := servicemsg.Active(xmlrpc.Q(c.Params[2]).Any())
	device, channel, ok := SplitChannel(addr)
	if !ok {
		return nil, &literpc.Fault{Code: -2, Message: "Invalid device"}
	}
	svc, _, err := s.serviceParams(ctx, iface, addr)
	if err != nil {
		return nil, err
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if native {
		v, err := send(c)
		if err != nil {
			return nil, err
		}
		if !on {
			// one "off" for the client: a rule for the same message goes too
			err = s.write(iface, device, func(r Rules) Rules { return s.lift(r, iface, device, channel, name, svc) })
		}
		if _, e := s.readList(ctx, iface, device, channel); e != nil {
			s.log().Debug("service messages: an interface's list of suppressed messages could not be read", "interface", iface, "address", addr, "err", e)
		}
		if s.OnChange != nil {
			s.OnChange()
		}
		return v, err
	}
	targets := []string{name}
	if name == "" {
		targets = plain(svc)
	} else if !contains(svc, name) {
		return nil, &literpc.Fault{Code: -5, Message: "Unknown parameter"}
	}
	err = s.write(iface, device, func(r Rules) Rules {
		if !on {
			return s.lift(r, iface, device, channel, name, svc)
		}
		for _, t := range targets {
			r.Suppressed = append(r.Suppressed, channel+":"+t)
			r.UntilClear = without(r.UntilClear, channel+":"+t)
		}
		return r
	})
	if err != nil {
		return nil, &literpc.Fault{Code: -1, Message: err.Error()}
	}
	return xmlrpc.NewString(""), nil
}

// lift takes a channel's rule for one parameter out, or every rule of the channel for "".
func (s *Service) lift(r Rules, iface, device, channel, name string, svc []string) Rules {
	var more []string
	for _, k := range plain(svc) {
		more = append(more, channel+":"+k)
	}
	r = s.expand(r, iface, device, more...)
	keep := func(list []string) []string {
		var out []string
		for _, e := range list {
			ch, k, _ := strings.Cut(e, ":")
			if ch == channel && (name == "" || k == name) {
				continue
			}
			out = append(out, e)
		}
		return out
	}
	r.Suppressed, r.UntilClear = keep(r.Suppressed), keep(r.UntilClear)
	return r
}

// Mask takes the suppressed messages out of an answer on its way to a client: getValue answers
// the value without the message, getParamset(<channel>, VALUES) has it in the masked members,
// getServiceMessages loses the entries. Everything else passes as it is.
func (s *Service) Mask(iface string, c literpc.Call, v *xmlrpc.Value) *xmlrpc.Value {
	if s == nil || v == nil {
		return v
	}
	s.mu.RLock()
	none := len(s.rules) == 0
	s.mu.RUnlock()
	if none {
		return v
	}
	switch c.Method {
	case "getValue":
		if s.Masked(iface, param(c, 0), param(c, 1)) {
			return quietValue(v)
		}
	case "getParamset":
		addr := param(c, 0)
		if !strings.EqualFold(param(c, 1), "VALUES") || v.Struct == nil {
			return v
		}
		var out *xmlrpc.Value
		for i, m := range v.Struct.Members {
			if m == nil || !s.Masked(iface, addr, m.Name) {
				continue
			}
			if out == nil {
				out = &xmlrpc.Value{Struct: &xmlrpc.Struct{Members: append([]*xmlrpc.Member{}, v.Struct.Members...)}}
			}
			out.Struct.Members[i] = &xmlrpc.Member{Name: m.Name, Value: quietValue(m.Value)}
		}
		if out != nil {
			return out
		}
	case "getServiceMessages":
		if v.Array == nil {
			return v
		}
		kept := make([]*xmlrpc.Value, 0, len(v.Array.Data))
		for _, e := range v.Array.Data {
			q := xmlrpc.Q(e)
			addr, key := q.Idx(0).String(), q.Idx(1).String()
			if q.Err() == nil && s.Masked(iface, addr, key) {
				continue
			}
			kept = append(kept, e)
		}
		if len(kept) != len(v.Array.Data) {
			return &xmlrpc.Value{Array: &xmlrpc.Array{Data: kept}}
		}
	}
	return v
}

// quietValue is the value that raises no message, in the answer's own XML-RPC type.
func quietValue(v *xmlrpc.Value) *xmlrpc.Value {
	if v == nil {
		return v
	}
	switch {
	case v.Boolean != "":
		return &xmlrpc.Value{Boolean: "0"}
	case v.I4 != "":
		return &xmlrpc.Value{I4: "0"}
	case v.Int != "":
		return &xmlrpc.Value{Int: "0"}
	case v.Double != "":
		return &xmlrpc.Value{Double: "0"}
	case v.Struct != nil || v.Array != nil:
		return v
	}
	return &xmlrpc.Value{}
}

// Drop says whether a bus message stays away from a stream: an event or a state confirmation of
// a suppressed datapoint that carries the message. The value without it passes.
func (s *Service) Drop(m rpcsub.Message) bool {
	if s == nil || (m.Type != "event" && m.Type != "state") || !servicemsg.Active(m.Value) {
		return false
	}
	return s.Masked(m.Interface, m.Address, m.Key)
}
