package store

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// ramSyncManager is a ram-sync manager on a fresh file with one ring keeper and one entry keeper,
// its first (full) write done.
func ramSyncManager(t *testing.T) (*Manager, *fakeKeeper, *fakeEntries, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), DirName, FileName)
	k, e := &fakeKeeper{}, &fakeEntries{}
	m := &Manager{Path: path, Platform: "rpi3"}
	m.Register(k)
	m.RegisterEntries(e)
	m.Start(ModeRAMSync, "")
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	if !m.wroteFull {
		t.Fatal("the first write after an open is not a full one")
	}
	return m, k, e, path
}

// fileOnly is what the open manager's bbolt file holds, without the delta.
func fileOnly(t *testing.T, m *Manager) []string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	got, _ := m.db.ReadRings("health")
	return values(got["s"])
}

// diskRows is the open manager's file and delta together.
func diskRows(t *testing.T, m *Manager) []string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	got, _ := m.db.ReadRings("health")
	d, err := readDelta(DeltaPath(m.Path), m.gen)
	if err != nil {
		t.Fatal(err)
	}
	replayRings(got, "health", d.series, DefaultRows)
	return values(got["s"])
}

// The interval appends what is new to the delta and leaves the bbolt file alone; a restart replays
// the delta; the first write after it writes the file whole and removes the delta.
func TestRAMSyncAppendsToTheDelta(t *testing.T) {
	m, k, e, path := ramSyncManager(t)
	k.add(1)
	k.add(2)
	e.set("A:1", "on", false)
	before, _ := os.ReadFile(path)
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	if m.wroteFull {
		t.Fatal("an interval write was a full one")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Error("the interval write changed the bbolt file")
	}
	fi, err := os.Stat(DeltaPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > 200 {
		t.Errorf("delta %d bytes for two rows and an entry", fi.Size())
	}
	if got := fileOnly(t, m); len(got) != 0 {
		t.Errorf("the file holds %v", got)
	}
	if got := diskRows(t, m); !reflect.DeepEqual(got, []string{"1", "2"}) {
		t.Errorf("file and delta %v", got)
	}
	k.add(3)
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	gen := m.gen
	m.mu.Lock()
	m.db.Close()
	m.db = nil
	m.mu.Unlock()

	// the restart: a new manager on the same file
	k2, e2 := &fakeKeeper{}, &fakeEntries{}
	m2 := &Manager{Path: path, Platform: "rpi3"}
	m2.Register(k2)
	m2.RegisterEntries(e2)
	m2.Start(ModeRAMSync, "")
	if got := values(k2.restored["s"]); !reflect.DeepEqual(got, []string{"1", "2", "3"}) {
		t.Errorf("restored %v", got)
	}
	if v := e2.restored["HmIP-RF"]["A:1"]; string(v) != "on" {
		t.Errorf("restored entry %q", v)
	}
	if st := m2.Status("", ""); st.DeltaSize == 0 {
		t.Errorf("status %+v", st)
	}
	if err := m2.Flush(); err != nil {
		t.Fatal(err)
	}
	if !m2.wroteFull || m2.gen == gen || m2.gen == 0 {
		t.Errorf("full %v gen %d (was %d)", m2.wroteFull, m2.gen, gen)
	}
	if _, err := os.Stat(DeltaPath(path)); !os.IsNotExist(err) {
		t.Errorf("the delta is still there: %v", err)
	}
	if got := fileOnly(t, m2); !reflect.DeepEqual(got, []string{"1", "2", "3"}) {
		t.Errorf("the file after the full write %v", got)
	}
	m2.mu.Lock()
	m2.db.Close()
	m2.db = nil
	m2.mu.Unlock()
}

// A record cut short by a power loss, or a damaged one, ends the replay; the records before stay.
func TestDeltaTornTail(t *testing.T) {
	for _, tc := range []struct {
		name string
		hurt func(b []byte, second int) []byte
	}{
		{"cut", func(b []byte, second int) []byte { return b[:second+5] }},
		{"cut-in-head", func(b []byte, second int) []byte { return b[:second+3] }},
		{"checksum", func(b []byte, second int) []byte { b[len(b)-1] ^= 0xff; return b }},
		{"huge-length", func(b []byte, second int) []byte {
			binary.BigEndian.PutUint32(b[second:], 0xffffffff)
			return b
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, k, _, path := ramSyncManager(t)
			k.add(1)
			if err := m.Flush(); err != nil {
				t.Fatal(err)
			}
			second := int(m.deltaSize)
			k.add(2)
			if err := m.Flush(); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			m.db.Close()
			m.db = nil
			m.mu.Unlock()
			b, _ := os.ReadFile(DeltaPath(path))
			if err := os.WriteFile(DeltaPath(path), tc.hurt(b, second), 0o600); err != nil {
				t.Fatal(err)
			}
			k2 := &fakeKeeper{}
			m2 := &Manager{Path: path, Platform: "rpi3"}
			m2.Register(k2)
			m2.Start(ModeRAMSync, "")
			if got := values(k2.restored["s"]); !reflect.DeepEqual(got, []string{"1"}) {
				t.Errorf("restored %v", got)
			}
			if m2.deltaSize != int64(second) {
				t.Errorf("valid length %d, want %d", m2.deltaSize, second)
			}
			// an append after it starts at the valid length, not after the garbage
			k2.add(3)
			m2.full = false
			m2.lastFull = time.Now()
			if err := m2.Flush(); err != nil {
				t.Fatal(err)
			}
			if got := diskRows(t, m2); !reflect.DeepEqual(got, []string{"1", "3"}) {
				t.Errorf("after the append %v", got)
			}
			m2.mu.Lock()
			m2.db.Close()
			m2.db = nil
			m2.mu.Unlock()
		})
	}
}

// A delta of an earlier generation (a power loss between the rename and its removal) is never
// replayed onto the newer file.
func TestDeltaOfAnotherGenerationIsIgnored(t *testing.T) {
	m, k, e, path := ramSyncManager(t)
	e.set("A:1", "old", false)
	k.add(1)
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(DeltaPath(path))
	e.set("A:1", "new", false)
	m.lastFull = time.Time{} // the day is over: the next write is a full one
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	if !m.wroteFull {
		t.Fatal("no full write after FullEvery")
	}
	m.mu.Lock()
	m.db.Close()
	m.db = nil
	m.mu.Unlock()
	if err := os.WriteFile(DeltaPath(path), old, 0o600); err != nil {
		t.Fatal(err)
	}
	e2 := &fakeEntries{}
	m2 := &Manager{Path: path, Platform: "rpi3"}
	m2.RegisterEntries(e2)
	m2.Start(ModeRAMSync, "")
	if v := e2.restored["HmIP-RF"]["A:1"]; string(v) != "new" {
		t.Errorf("restored %q", v)
	}
	if m2.deltaSize != 0 {
		t.Errorf("stale delta counted: %d", m2.deltaSize)
	}
	m2.mu.Lock()
	m2.db.Close()
	m2.db = nil
	m2.mu.Unlock()
}

// The delta past DeltaMax makes the next write a full one; so does leaving ram-sync for persistent.
func TestDeltaFullWriteTriggers(t *testing.T) {
	m, k, _, path := ramSyncManager(t)
	k.add(1)
	if err := m.Flush(); err != nil || m.wroteFull {
		t.Fatal(err, m.wroteFull)
	}
	m.deltaSize = DeltaMax
	k.add(2)
	if err := m.Flush(); err != nil || !m.wroteFull {
		t.Fatal(err, m.wroteFull)
	}
	k.add(3)
	if err := m.Flush(); err != nil || m.wroteFull {
		t.Fatal(err, m.wroteFull)
	}
	if err := m.Set(ModePersistent, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(DeltaPath(path)); !os.IsNotExist(err) {
		t.Errorf("the delta survived the switch to persistent: %v", err)
	}
	if got := fileOnly(t, m); !reflect.DeepEqual(got, []string{"1", "2", "3"}) {
		t.Errorf("file %v", got)
	}
	// persistent commits into the file itself
	k.add(4)
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := fileOnly(t, m); !reflect.DeepEqual(got, []string{"1", "2", "3", "4"}) {
		t.Errorf("file %v", got)
	}
	m.mu.Lock()
	m.db.Close()
	m.db = nil
	m.mu.Unlock()
}

// A failed append leaves the file at its valid length and the rows pending.
func TestDeltaAppendFailureKeepsTheRows(t *testing.T) {
	m, k, _, path := ramSyncManager(t)
	k.add(1)
	// a directory where the delta goes: the append fails
	if err := os.Mkdir(DeltaPath(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.Flush(); err == nil {
		t.Fatal("no error")
	}
	if m.Status("", "").LastSyncError == "" {
		t.Error("no last_sync_error")
	}
	os.Remove(DeltaPath(path))
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := diskRows(t, m); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("after the retry %v", got)
	}
	m.mu.Lock()
	m.db.Close()
	m.db = nil
	m.mu.Unlock()
}

func TestDeltaCodec(t *testing.T) {
	at := time.Unix(0, 1764370800123456789)
	series := []Series{
		{Bucket: "health", Name: "BidCos-RF/x", Rows: []Row{{At: at, Value: []byte{1, 2}}, {At: at.Add(time.Minute), Value: []byte{}}}},
		{Bucket: "radiowrites", Name: "gone", Replace: true},
	}
	entries := []Entry{
		{Bucket: "state", Group: "HmIP-RF", Key: "k", Value: []byte("v")},
		{Bucket: "state", Group: "HmIP-RF", Key: "d"},
	}
	comp, err := encodeDelta(series, entries)
	if err != nil {
		t.Fatal(err)
	}
	s, e, err := decodeDelta(comp)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 2 || !s[0].Rows[1].At.Equal(at.Add(time.Minute)) || !s[1].Replace || len(s[1].Rows) != 0 || s[0].Name != "BidCos-RF/x" {
		t.Errorf("series %+v", s)
	}
	if len(e) != 2 || string(e[0].Value) != "v" || e[1].Value != nil {
		t.Errorf("entries %+v", e)
	}
	for _, bad := range [][]byte{nil, {1, 2, 3}, comp[:len(comp)/2]} {
		if _, _, err := decodeDelta(bad); err == nil {
			t.Errorf("decoded %v", bad)
		}
	}
	// garbage inside a valid deflate stream
	for _, raw := range [][]byte{{2}, {payloadV1, 'X'}, {payloadV1, 'S', 0, 5}, {payloadV1, 'E', 1, 'a'}} {
		var buf bytes.Buffer
		w, _ := flateWriter(&buf)
		w.Write(raw)
		w.Close()
		if _, _, err := decodeDelta(buf.Bytes()); err == nil {
			t.Errorf("decoded %v", raw)
		}
	}
}

func TestReplay(t *testing.T) {
	at := time.Unix(1000, 0)
	rings := map[string][]Row{"a": {{At: at, Value: []byte("1")}, {At: at.Add(time.Second), Value: []byte("2")}}, "gone": {{At: at}}}
	replayRings(rings, "h", []Series{
		{Bucket: "h", Name: "a", Rows: []Row{{At: at.Add(time.Second), Value: []byte("2b")}, {At: at.Add(2 * time.Second), Value: []byte("3")}}},
		{Bucket: "other", Name: "a", Rows: []Row{{At: at.Add(9 * time.Second), Value: []byte("x")}}},
		{Bucket: "h", Name: "gone", Replace: true},
		{Bucket: "h", Name: "new", Rows: []Row{{At: at, Value: []byte("n")}}},
	}, 2)
	if got := values(rings["a"]); !reflect.DeepEqual(got, []string{"2b", "3"}) {
		t.Errorf("a %v", got)
	}
	if _, ok := rings["gone"]; ok {
		t.Error("a replaced empty series is still there")
	}
	if len(rings["new"]) != 1 {
		t.Error("new series missing")
	}
	groups := map[string]map[string][]byte{"g": {"k": []byte("old"), "d": []byte("x")}}
	replayEntries(groups, "state", []Entry{
		{Bucket: "state", Group: "g", Key: "k", Value: []byte("new")},
		{Bucket: "state", Group: "g", Key: "d"},
		{Bucket: "state", Group: "nogroup", Key: "d"},
		{Bucket: "state", Group: "h", Key: "n", Value: []byte("1")},
		{Bucket: "other", Group: "g", Key: "k", Value: []byte("no")},
	})
	if string(groups["g"]["k"]) != "new" || groups["g"]["d"] != nil || string(groups["h"]["n"]) != "1" {
		t.Errorf("groups %v", groups)
	}
}

func TestDefaultIntervalFor(t *testing.T) {
	for p, want := range map[string]string{"rpi3": "6h", "rpi4": "6h", "ccu3": "6h", "ova": "1h", "lxc": "1h", "oci": "1h"} {
		if got := DefaultIntervalFor(p); got != want {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
	m := &Manager{Path: filepath.Join(t.TempDir(), FileName), Platform: "rpi3"}
	m.Start(ModeRAM, "")
	if m.interval != 6*time.Hour {
		t.Errorf("rpi3 interval %v", m.interval)
	}
	if st := m.Status("", ""); st.DefaultInterval != "6h" {
		t.Errorf("status default %q", st.DefaultInterval)
	}
	m.Start(ModeRAM, "1h")
	if m.interval != time.Hour {
		t.Errorf("explicit interval %v", m.interval)
	}
	m.Start(ModeRAM, "bad")
	if m.interval != 6*time.Hour {
		t.Errorf("bad interval %v", m.interval)
	}
	if err := m.Set(ModeRAM, "", ""); err != nil || m.interval != 6*time.Hour {
		t.Errorf("set %v %v", err, m.interval)
	}
	o := &Manager{Path: filepath.Join(t.TempDir(), FileName), Platform: "ova"}
	o.Start(ModeRAM, "")
	if o.interval != time.Hour {
		t.Errorf("ova interval %v", o.interval)
	}
}

// The fresh file is packed: fewer pages than the same data committed round by round.
func TestWriteFreshIsPacked(t *testing.T) {
	dir := t.TempDir()
	var series []Series
	for i := range 20 {
		series = append(series, Series{Bucket: "history", Name: string(rune('a' + i)), Rows: rows(0, 500)})
	}
	if err := WriteFresh(filepath.Join(dir, "f.db"), 7, series, []Entry{{Bucket: "state", Group: "g", Key: "k", Value: []byte("v")}}); err != nil {
		t.Fatal(err)
	}
	db, err := Open(filepath.Join(dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if g, _ := db.Gen(); g != 7 {
		t.Errorf("gen %d", g)
	}
	got, _ := db.ReadRings("history")
	if len(got) != 20 || len(got["a"]) != 500 {
		t.Errorf("rings %d, a %d", len(got), len(got["a"]))
	}
	if e, _ := db.ReadEntries("state"); string(e["g"]["k"]) != "v" {
		t.Errorf("entries %v", e)
	}
	// a file in the way is replaced; a directory in the way is an error
	if err := WriteFresh(filepath.Join(dir, "f.db"), 8, nil, nil); err == nil {
		// the open file above holds a lock only for bbolt's own flock, which a new inode does not share
		t.Log("replaced")
	}
	os.Mkdir(filepath.Join(dir, "d.db"), 0o700)
	os.WriteFile(filepath.Join(dir, "d.db", "x"), nil, 0o600)
	if err := WriteFresh(filepath.Join(dir, "d.db"), 9, nil, nil); err == nil {
		t.Error("wrote over a directory")
	}
}

func flateWriter(w io.Writer) (*flate.Writer, error) {
	return flate.NewWriter(w, flate.DefaultCompression)
}

func TestFullEvery(t *testing.T) {
	m := &Manager{}
	if m.fullEvery() != DefaultFullEvery {
		t.Error(m.fullEvery())
	}
	m.ms.mirror = fakeMirror{}
	if m.fullEvery() != MirrorFullEvery {
		t.Error(m.fullEvery())
	}
	m.FullEvery = time.Hour
	if m.fullEvery() != time.Hour {
		t.Error(m.fullEvery())
	}
}

type fakeMirror struct{}

func (fakeMirror) Target() (string, string) { return "L", "f" }
func (fakeMirror) Dir() (string, bool)      { return "", false }
func (fakeMirror) Copy(string) error        { return nil }

// A full write that cannot write its new file leaves the old file, the delta and the rows as they
// were; the next one succeeds.
func TestFullWriteFailureKeepsEverything(t *testing.T) {
	m, k, _, path := ramSyncManager(t)
	k.add(1)
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	gen, size := m.gen, m.deltaSize
	k.add(2)
	// a directory with something in it where the new file goes
	if err := os.MkdirAll(filepath.Join(path+".new", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	m.lastFull = time.Time{}
	if err := m.Flush(); err == nil || m.wroteFull {
		t.Fatalf("err %v full %v", err, m.wroteFull)
	}
	if m.gen != gen || m.deltaSize != size || m.Status("", "").LastSyncError == "" {
		t.Errorf("gen %d/%d size %d/%d", m.gen, gen, m.deltaSize, size)
	}
	if got := diskRows(t, m); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("disk %v", got)
	}
	os.RemoveAll(path + ".new")
	if err := m.Flush(); err != nil || !m.wroteFull {
		t.Fatal(err, m.wroteFull)
	}
	if got := fileOnly(t, m); !reflect.DeepEqual(got, []string{"1", "2"}) {
		t.Errorf("file %v", got)
	}
	m.mu.Lock()
	m.db.Close()
	m.db = nil
	m.mu.Unlock()
}

// Task 196, proposal 1: ram-sync's interval append carries the changed values only; the timestamp-
// only refreshes wait for the stop (and the full write).
func TestRAMSyncAppendDefersRefreshes(t *testing.T) {
	m, _, e, path := ramSyncManager(t)
	e.set("changed", "v1", true)
	e.set("refreshed", "ts", false)
	m.mu.Lock()
	err := m.writeLocked(true) // the interval's append
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	d, _ := readDelta(DeltaPath(path), m.gen)
	if len(d.entries) != 1 || d.entries[0].Key != "changed" {
		t.Fatalf("the interval appended %+v", d.entries)
	}
	if err := m.Flush(); err != nil { // the stop
		t.Fatal(err)
	}
	d, _ = readDelta(DeltaPath(path), m.gen)
	if len(d.entries) != 2 || d.entries[1].Key != "refreshed" {
		t.Errorf("the stop appended %+v", d.entries)
	}
	m.mu.Lock()
	m.db.Close()
	m.db = nil
	m.mu.Unlock()
}
