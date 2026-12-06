package meta

import (
	"encoding/json"
	"testing"
)

func moveStore(t *testing.T) *Store {
	t.Helper()
	d := NewDocument()
	d.Revision = 5
	d.Enums["room"].Tree = []*Node{{ID: "bad", Name: "Bad"}}
	d.Objects["X.OLD"] = &Object{Name: "Alt", Enums: []string{"room/bad"}, Meta: map[string]json.RawMessage{
		"servicemessages": json.RawMessage(`{"suppressed":["0:LOWBAT"]}`), "a": json.RawMessage(`1`)}}
	d.Objects["X.OLD:1"] = &Object{Name: "Kanal", Enums: []string{}, Meta: map[string]json.RawMessage{}}
	d.Objects["X.NEW"] = &Object{Name: "Neu", Enums: []string{}, Meta: map[string]json.RawMessage{"b": json.RawMessage(`2`)}, Orphaned: true}
	s, err := New(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMoveObjects(t *testing.T) {
	five, four := uint64(5), uint64(4)
	tests := []struct {
		name    string
		ifMatch *uint64
		moves   []Move
		err     Code
		changed bool
		check   func(t *testing.T, d *Document)
	}{
		{name: "empty list", moves: nil},
		{name: "bad target ref", moves: []Move{{From: "X.OLD", To: "nodot"}}, err: ErrInvalidRef},
		{name: "two moves to one target", moves: []Move{{From: "X.OLD", To: "X.NEW"}, {From: "X.OLD:1", To: "X.NEW"}}, err: ErrInvalidMove},
		{name: "a source moves twice", moves: []Move{{From: "X.OLD", To: "X.NEW"}, {From: "X.OLD", To: "X.NEW:1"}}, err: ErrInvalidMove},
		{name: "a target is a source", moves: []Move{{From: "X.OLD", To: "X.NEW"}, {From: "X.NEW", To: "X.OTHER"}}, err: ErrInvalidMove},
		{name: "revision conflict", ifMatch: &four, moves: []Move{{From: "X.OLD", To: "X.NEW"}}, err: ErrRevisionConflict},
		{name: "nothing at the source", moves: []Move{{From: "X.GONE", To: "X.NEW"}}},
		{name: "old wins, the target's own namespace and flag stay, a rewrite drops one", ifMatch: &five,
			moves: []Move{{From: "X.OLD", To: "X.NEW", Meta: map[string]json.RawMessage{"servicemessages": json.RawMessage(` null `), "c": json.RawMessage(`3`)}}}, changed: true,
			check: func(t *testing.T, d *Document) {
				o := d.Objects["X.NEW"]
				if o == nil || o.Name != "Alt" || len(o.Enums) != 1 || !o.Orphaned || string(o.Meta["a"]) != "1" || string(o.Meta["b"]) != "2" {
					t.Fatalf("moved object: %+v", o)
				}
				if _, ok := o.Meta["servicemessages"]; ok {
					t.Fatal("the dropped namespace came along")
				}
				if _, ok := o.Meta["c"]; ok {
					t.Fatal("a rewrite of a namespace the source lacks was added")
				}
				if _, ok := d.Objects["X.OLD"]; ok {
					t.Fatal("the source stayed")
				}
			}},
		{name: "a rewrite replaces a namespace; a new target", moves: []Move{{From: "X.OLD", To: "X.NEW2", Meta: map[string]json.RawMessage{"a": json.RawMessage(`7`)}}}, changed: true,
			check: func(t *testing.T, d *Document) {
				o := d.Objects["X.NEW2"]
				if o == nil || o.Name != "Alt" || o.Orphaned || string(o.Meta["a"]) != "7" {
					t.Fatalf("moved object: %+v", o)
				}
			}},
		{name: "an object without enums keeps the target's", moves: []Move{{From: "X.OLD:1", To: "X.OLD"}}, changed: true,
			check: func(t *testing.T, d *Document) {
				if o := d.Objects["X.OLD"]; o.Name != "Kanal" || len(o.Enums) != 1 || o.Enums[0] != "room/bad" {
					t.Fatalf("moved object: %+v", o)
				}
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := moveStore(t)
			rev, changed, err := s.MoveObjects(tc.ifMatch, tc.moves)
			if tc.err != "" {
				if err == nil || errCode(err) != tc.err {
					t.Fatalf("want %s, got %v", tc.err, err)
				}
				if rev != 5 || s.Revision() != 5 {
					t.Fatalf("a refused move moved the revision to %d", rev)
				}
				return
			}
			if err != nil || changed != tc.changed {
				t.Fatalf("changed %v err %v", changed, err)
			}
			if changed && rev != 6 {
				t.Fatalf("revision %d", rev)
			}
			if tc.check != nil {
				tc.check(t, s.Snapshot())
			}
		})
	}
}

// A move that would leave an invalid document (a path the store does not have) is refused whole.
func TestMoveObjectsValidates(t *testing.T) {
	d := NewDocument()
	d.Objects["X.A"] = &Object{Name: "A", Enums: []string{}, Meta: map[string]json.RawMessage{"m": json.RawMessage(`{}`)}}
	s, err := New(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	big := make([]byte, 17*1024)
	for i := range big {
		big[i] = 'x'
	}
	raw, _ := json.Marshal(string(big))
	if _, _, err := s.MoveObjects(nil, []Move{{From: "X.A", To: "X.B", Meta: map[string]json.RawMessage{"m": raw}}}); err == nil {
		t.Fatal("an oversized object was moved")
	}
	if _, err := s.GetObject("X.A"); err != nil {
		t.Fatal("the refused move removed the source")
	}
}
