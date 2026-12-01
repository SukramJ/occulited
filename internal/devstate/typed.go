package devstate

import (
	"context"
	"math"
	"strconv"
	"strings"

	"github.com/hobbyquaker/occulited/internal/addoniface"
)

// Typed values (occulited B-207). hmipserver's face of the virtual heating groups answers many
// datapoints as untyped XML-RPC values - <value>false</value>, <value>20.0</value> - which arrive
// as strings: a LOWBAT "false" is truthy to every client that takes it as it comes, and a
// temperature "20.0" is no number. So a string reported for a datapoint whose paramset
// description says another TYPE is cast to that type before the store keeps it and before the
// stream carries it. A string that is no value of the type (a BOOL "20.0", which the groups answer
// for a datapoint they never had a value for) is no report at all: it is not kept, and an entry
// that held such a string goes.

// Typed is v as a value of the paramset TYPE typ. Only a string is ever changed, and only for
// BOOL, ACTION, FLOAT, INTEGER and ENUM; ok is false for a string that is no value of the type.
func Typed(typ string, v any) (out any, ok bool) {
	s, isString := v.(string)
	if !isString {
		return v, true
	}
	text := strings.TrimSpace(s)
	switch typ {
	case "BOOL", "ACTION":
		switch text {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		}
		return nil, false
	case "FLOAT":
		f, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return f, true
	case "INTEGER", "ENUM":
		f, err := strconv.ParseFloat(text, 64)
		if err != nil || f != math.Trunc(f) || math.Abs(f) > math.MaxInt32 {
			return nil, false
		}
		return int(f), true
	}
	return v, true
}

// typed is a reported value as the store takes it: normalized, and a string cast to the
// datapoint's type where TypeOf knows it (ask: the description may be asked from the interface
// process - the sweep; an event does not wait for it). ok false: no value of its type, the report
// is dropped and so is an entry that held a string. An addon's interface is taken as it reports.
func (s *Store) typed(ctx context.Context, iface, address, dp string, v any, ask bool) (any, bool) {
	v = Normalize(v)
	if _, isString := v.(string); !isString || s.TypeOf == nil || addoniface.Is(iface) {
		return v, true
	}
	out, ok := Typed(s.TypeOf(ctx, iface, address, dp, ask), v)
	if ok {
		return out, true
	}
	k := key(iface, address, dp)
	s.mu.Lock()
	held := false
	if en := s.m[k]; en != nil {
		_, held = en.value.(string)
	}
	if held {
		delete(s.m, k)
		if s.deleted == nil {
			s.deleted = map[string]bool{}
		}
		s.deleted[k] = true
	}
	s.mu.Unlock()
	if held && s.Kick != nil {
		s.Kick()
	}
	return nil, false
}
