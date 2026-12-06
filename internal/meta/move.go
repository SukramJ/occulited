package meta

import (
	"bytes"
	"encoding/json"
)

// Move is one object of MoveObjects: the object at From goes to To (occulited task 226: a device
// an interface process replaced by another, and its channels).
type Move struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Meta rewrites From's namespaces on the way: a value replaces the namespace, null drops it
	// (a rule the new device has no datapoint for, say).
	Meta map[string]json.RawMessage `json:"meta,omitempty"`
}

// MoveObjects moves objects to other refs as one revision, all or nothing - the owner's operation
// for a replaced device (docs/meta-format.md, *A replaced device*). The moved object wins over an
// object To already has: its name (whatever it is), its enums when it has any, and each of its namespaces
// overwrite the existing object's; what only the object at To has stays, and so does To's
// orphaned flag (a new object at To is not orphaned). The object at From is removed. A From
// without an object is skipped, so a move that arrives twice changes nothing the second time.
// Each move is an object.updated of To and an object.deleted of From, in the order given.
func (s *Store) MoveObjects(ifMatch *uint64, moves []Move) (uint64, bool, error) {
	from, to := map[string]bool{}, map[string]bool{}
	for _, m := range moves {
		if err := ValidateRef(m.From); err != nil {
			return s.Revision(), false, err
		}
		if err := ValidateRef(m.To); err != nil {
			return s.Revision(), false, err
		}
		if m.From == m.To || from[m.From] || to[m.To] {
			return s.Revision(), false, errf(ErrInvalidMove, "%q to %q: a ref moves once, to another ref, and two moves never share a target", m.From, m.To)
		}
		from[m.From], to[m.To] = true, true
	}
	for _, m := range moves {
		if to[m.From] || from[m.To] {
			return s.Revision(), false, errf(ErrInvalidMove, "%q to %q: a ref is both a source and a target", m.From, m.To)
		}
		for ns := range m.Meta {
			if err := ValidateID(ns); err != nil {
				return s.Revision(), false, errf(ErrInvalidID, "meta namespace %q is invalid", ns)
			}
		}
	}
	return s.mutate(ifMatch, func(d *Document) (bool, []Event, error) {
		var events []Event
		for _, m := range moves {
			old, ok := d.Objects[m.From]
			if !ok {
				continue
			}
			o := moved(old, m, d.Objects[m.To])
			delete(d.Objects, m.From)
			d.Objects[m.To] = o
			events = append(events, Event{Kind: "object.updated", Ref: m.To, Value: o.clone()}, Event{Kind: "object.deleted", Ref: m.From})
		}
		return len(events) > 0, events, nil
	})
}

// moved is the object at To after the move of old there; cur is what To held (nil: nothing).
func moved(old *Object, m Move, cur *Object) *Object {
	o := &Object{Enums: []string{}, Meta: map[string]json.RawMessage{}}
	if cur != nil {
		o = cur.clone()
	}
	o.Name = old.Name // always, a default name that spells the old address too (maintainer, 2026-12-06)
	if len(old.Enums) > 0 {
		o.Enums = append([]string{}, old.Enums...)
	}
	for ns, v := range old.Meta {
		if w, ok := m.Meta[ns]; ok {
			if w == nil || bytes.Equal(bytes.TrimSpace(w), []byte("null")) {
				continue
			}
			v = w
		}
		o.Meta[ns] = append(json.RawMessage{}, v...)
	}
	return o
}
