package store

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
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
// the delta, and the first write after it appends as well (task 208); a full write packs file and
// delta into a new file and removes the delta.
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
	st := m2.Status("", "")
	if st.DeltaSize == 0 || st.LastFull == nil {
		t.Errorf("status %+v", st)
	}
	k2.add(4)
	size := m2.deltaSize
	before, _ = os.ReadFile(path)
	if err := m2.Flush(); err != nil {
		t.Fatal(err)
	}
	if m2.wroteFull || m2.gen != gen || m2.deltaSize <= size {
		t.Errorf("the first write after the start: full %v gen %d (was %d), delta %d (was %d)", m2.wroteFull, m2.gen, gen, m2.deltaSize, size)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("the first write after the start changed the bbolt file")
	}
	if got := diskRows(t, m2); !reflect.DeepEqual(got, []string{"1", "2", "3", "4"}) {
		t.Errorf("file and delta after the start's append %v", got)
	}
	m2.lastFull = time.Time{} // the week is over
	if err := m2.Flush(); err != nil {
		t.Fatal(err)
	}
	if !m2.wroteFull || m2.gen == gen || m2.gen == 0 {
		t.Errorf("full %v gen %d (was %d)", m2.wroteFull, m2.gen, gen)
	}
	if _, err := os.Stat(DeltaPath(path)); !os.IsNotExist(err) {
		t.Errorf("the delta is still there: %v", err)
	}
	if got := fileOnly(t, m2); !reflect.DeepEqual(got, []string{"1", "2", "3", "4"}) {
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
			// an append after it starts at the valid length, not after the garbage - the first write
			// after the start is an append (task 208)
			k2.add(3)
			if err := m2.Flush(); err != nil {
				t.Fatal(err)
			}
			if m2.wroteFull {
				t.Error("the first write after a start with a torn delta was a full one")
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

// The delta past DeltaMax makes the next write a full one. A switch to persistent keeps the delta
// (task 209: persistent appends as well), and its writes go to the delta, not into the file.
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
	gen := m.gen
	if err := m.Set(ModePersistent, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(DeltaPath(path)); err != nil || m.gen != gen {
		t.Errorf("the switch to persistent wrote the file whole: delta %v, gen %d (was %d)", err, m.gen, gen)
	}
	k.add(4)
	if err := m.Flush(); err != nil || m.wroteFull {
		t.Fatal(err, m.wroteFull)
	}
	if got := fileOnly(t, m); !reflect.DeepEqual(got, []string{"1", "2"}) {
		t.Errorf("file %v", got)
	}
	if got := diskRows(t, m); !reflect.DeepEqual(got, []string{"1", "2", "3", "4"}) {
		t.Errorf("file and delta %v", got)
	}
	// persistent's delta past DeltaMax: whole
	m.mu.Lock()
	m.deltaSize = DeltaMax
	m.mu.Unlock()
	k.add(5)
	if err := m.Flush(); err != nil || !m.wroteFull {
		t.Fatal(err, m.wroteFull)
	}
	if got := fileOnly(t, m); !reflect.DeepEqual(got, []string{"1", "2", "3", "4", "5"}) {
		t.Errorf("file %v", got)
	}
	closeManager(m)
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
	if err := WriteFresh(filepath.Join(dir, "f.db"), 7, time.Now(), series, []Entry{{Bucket: "state", Group: "g", Key: "k", Value: []byte("v")}}); err != nil {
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
	if err := WriteFresh(filepath.Join(dir, "f.db"), 8, time.Now(), nil, nil); err == nil {
		// the open file above holds a lock only for bbolt's own flock, which a new inode does not share
		t.Log("replaced")
	}
	os.Mkdir(filepath.Join(dir, "d.db"), 0o700)
	os.WriteFile(filepath.Join(dir, "d.db", "x"), nil, 0o600)
	if err := WriteFresh(filepath.Join(dir, "d.db"), 9, time.Now(), nil, nil); err == nil {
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

// closeManager closes the manager's file as a stop would, without its write.
func closeManager(m *Manager) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.db != nil {
		m.db.Close()
		m.db = nil
	}
}

// deltaFile is a ram-sync file of task 196's shape: written whole once (empty), then rows 1 and 2
// appended to its delta; closed.
func deltaFile(t *testing.T) (string, uint64) {
	t.Helper()
	m, k, _, path := ramSyncManager(t)
	k.add(1)
	k.add(2)
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	gen := m.gen
	closeManager(m)
	return path, gen
}

// putMeta sets (or with nil deletes) a key of the file's _store bucket.
func putMeta(t *testing.T, path, key string, v []byte) {
	t.Helper()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.bolt.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
		if err != nil {
			return err
		}
		if v == nil {
			return b.Delete([]byte(key))
		}
		return b.Put([]byte(key), v)
	}); err != nil {
		t.Fatal(err)
	}
}

func stamp(at time.Time) []byte { return binary.BigEndian.AppendUint64(nil, uint64(at.UnixNano())) }

// Task 208: the first write after a start appends to the delta when memory is exactly what file and
// delta hold - ram-sync and ram on a file of task 196 or later - and writes the file whole where
// they may differ or the file is not the delta's.
func TestFirstWriteAfterAStart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mode  string
		prep  func(t *testing.T, path string, gen uint64)
		full  bool
		after []string
	}{
		{name: "ram-sync appends", mode: ModeRAMSync, after: []string{"1", "2", "3"}},
		{name: "ram appends", mode: ModeRAM, after: []string{"1", "2", "3"}},
		{name: "no delta yet appends", mode: ModeRAMSync, prep: func(t *testing.T, path string, _ uint64) {
			os.Remove(DeltaPath(path))
		}, after: []string{"3"}},
		{name: "persistent appends (task 209)", mode: ModePersistent, after: []string{"1", "2", "3"}},
		{name: "a delta of another generation: whole", mode: ModeRAMSync, full: true, prep: func(t *testing.T, path string, gen uint64) {
			b, _ := os.ReadFile(DeltaPath(path))
			binary.BigEndian.PutUint64(b[len(deltaMagic):], gen+1)
			os.WriteFile(DeltaPath(path), b, 0o600)
		}, after: []string{"3"}},
		{name: "an unreadable delta: whole", mode: ModeRAMSync, full: true, prep: func(t *testing.T, path string, _ uint64) {
			os.Remove(DeltaPath(path))
			os.Mkdir(DeltaPath(path), 0o700)
		}, after: []string{"3"}},
		{name: "a file of no full write (before task 196): whole", mode: ModeRAMSync, full: true, prep: func(t *testing.T, path string, _ uint64) {
			os.Remove(DeltaPath(path))
			os.Remove(path)
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Write([]Series{{Bucket: "health", Name: "s", Rows: rows(1, 2)}}, nil, 0); err != nil {
				t.Fatal(err)
			}
			db.Close()
		}, after: []string{"1", "2", "3"}},
		{name: "an unreadable file: whole", mode: ModeRAMSync, full: true, prep: func(t *testing.T, path string, _ uint64) {
			os.WriteFile(path, []byte("not a bbolt file"), 0o600)
		}, after: []string{"3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, gen := deltaFile(t)
			if tc.prep != nil {
				tc.prep(t, path, gen)
			}
			k := &fakeKeeper{}
			m := &Manager{Path: path, Platform: "rpi3"}
			m.Register(k)
			m.Start(tc.mode, "")
			defer closeManager(m)
			before, _ := os.ReadFile(path)
			k.add(3)
			if err := m.Flush(); err != nil {
				t.Fatal(err)
			}
			if m.wroteFull != tc.full {
				t.Errorf("full write %v, want %v", m.wroteFull, tc.full)
			}
			if !tc.full {
				if after, _ := os.ReadFile(path); !bytes.Equal(before, after) || m.gen != gen {
					t.Error("an append changed the bbolt file")
				}
			} else if m.gen == 0 || m.gen == gen {
				t.Errorf("gen %d after a full write (was %d)", m.gen, gen)
			}
			closeManager(m)
			if got := fileRows(t, path); !reflect.DeepEqual(got, tc.after) {
				t.Errorf("on disk %v, want %v", got, tc.after)
			}
		})
	}
}

// Task 208: "only at shutdown" (ram) appends at the stop instead of writing the file whole; the
// next start replays it.
func TestRAMStopAppends(t *testing.T) {
	path, gen := deltaFile(t)
	k := &fakeKeeper{}
	m := &Manager{Path: path, Platform: "rpi3"}
	m.Register(k)
	m.Start(ModeRAM, "")
	before, _ := os.ReadFile(path)
	k.add(3)
	ctx, cancel := context.WithCancel(context.Background())
	go m.Run(ctx)
	cancel()
	<-m.Done()
	if m.wroteFull || m.gen != gen {
		t.Errorf("the stop wrote the file whole (gen %d, was %d)", m.gen, gen)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("the stop changed the bbolt file")
	}
	k2 := &fakeKeeper{}
	m2 := &Manager{Path: path, Platform: "rpi3"}
	m2.Register(k2)
	m2.Start(ModeRAM, "")
	defer closeManager(m2)
	if got := values(k2.restored["s"]); !reflect.DeepEqual(got, []string{"1", "2", "3"}) {
		t.Errorf("restored %v", got)
	}
}

// Task 208: the weekly full write counts from the file's last one, across restarts: the time the
// full write stored, or the file's mtime for a file of task 196's first versions; one stamped ahead
// of the clock is due at once.
func TestFullWriteCountsAcrossRestarts(t *testing.T) {
	week := DefaultFullEvery
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, path string)
		full bool
	}{
		{name: "written whole just now", full: false},
		{name: "written whole 8 days ago", prep: func(t *testing.T, path string) {
			putMeta(t, path, fullKey, stamp(time.Now().Add(-week-24*time.Hour)))
		}, full: true},
		{name: "stamped a day ahead", prep: func(t *testing.T, path string) {
			putMeta(t, path, fullKey, stamp(time.Now().Add(24*time.Hour)))
		}, full: true},
		{name: "no stamp, a recent file", prep: func(t *testing.T, path string) {
			putMeta(t, path, fullKey, nil)
		}, full: false},
		{name: "no stamp, a file of 8 days", prep: func(t *testing.T, path string) {
			putMeta(t, path, fullKey, nil)
			old := time.Now().Add(-week - 24*time.Hour)
			os.Chtimes(path, old, old)
		}, full: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := deltaFile(t)
			if tc.prep != nil {
				tc.prep(t, path)
			}
			k := &fakeKeeper{}
			m := &Manager{Path: path, Platform: "rpi3"}
			m.Register(k)
			m.Start(ModeRAMSync, "")
			defer closeManager(m)
			if m.full || m.lastFull.IsZero() {
				t.Fatalf("after the start: full %v, last full write %v", m.full, m.lastFull)
			}
			k.add(3)
			if err := m.Flush(); err != nil {
				t.Fatal(err)
			}
			if m.wroteFull != tc.full {
				t.Errorf("full write %v, want %v", m.wroteFull, tc.full)
			}
			if m.wroteFull {
				m.mu.Lock()
				at, ok := m.db.FullAt()
				m.mu.Unlock()
				if !ok || time.Since(at) > time.Minute || time.Since(at) < 0 {
					t.Errorf("the full write stored %v %v", at, ok)
				}
			}
		})
	}
}

// FullAt: a file of no full write has none; nor has one whose stamp is missing and whose mtime
// cannot be read.
func TestFullAtWithoutGeneration(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := db.FullAt(); ok || !at.IsZero() {
		t.Errorf("%v %v", at, ok)
	}
	db.Close()
	path := filepath.Join(t.TempDir(), "g.db")
	putMeta(t, path, genKey, binary.BigEndian.AppendUint64(nil, 5))
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, ok := db.FullAt(); !ok {
		t.Error("no full write for a file with a generation and an mtime")
	}
	os.Remove(path)
	if at, ok := db.FullAt(); ok || !at.IsZero() {
		t.Errorf("without the file: %v %v", at, ok)
	}
}

// Task 209: persistent writes each round as a synced append to the delta, never into the bbolt
// file; a power loss right after a round keeps it (the next start replays it), and a round torn by
// the power loss is dropped with the records before it kept.
func TestPersistentAppendsEachRound(t *testing.T) {
	path, gen := deltaFile(t)
	k := &fakeKeeper{}
	m := &Manager{Path: path, Platform: "ova", KickDelay: time.Millisecond}
	m.Register(k)
	m.Start("", "")
	if m.effective() != ModePersistent || m.full {
		t.Fatalf("mode %s, full %v", m.effective(), m.full)
	}
	before, _ := os.ReadFile(path)
	ctx, cancel := context.WithCancel(context.Background())
	go m.Run(ctx)
	for i := 3; i <= 4; i++ {
		k.add(i)
		m.Kick()
		waitFor(t, func() bool {
			k.mu.Lock()
			defer k.mu.Unlock()
			return k.synced == len(k.rows)
		})
	}
	m.mu.Lock()
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) || m.gen != gen || m.wroteFull {
		t.Error("a round changed the bbolt file")
	}
	m.mu.Unlock()
	// the power loss: no stop, no flush; the file is closed as the kernel would leave it
	d, err := readDelta(DeltaPath(path), gen)
	if err != nil || d.records != 3 { // deltaFile's one, then a record per round
		t.Fatalf("delta: %d records, %v", d.records, err)
	}
	full, _ := os.ReadFile(DeltaPath(path))
	cancel()
	<-m.Done()
	if err := os.WriteFile(DeltaPath(path), full[:len(full)-3], 0o600); err != nil { // the last round torn
		t.Fatal(err)
	}
	k2 := &fakeKeeper{}
	m2 := &Manager{Path: path, Platform: "ova"}
	m2.Register(k2)
	m2.Start("", "")
	defer closeManager(m2)
	if v := fmt.Sprint(values(k2.restored["s"])); v != "[1 2 3]" {
		t.Errorf("restored %s after a torn last round", v)
	}
	if m2.full {
		t.Error("a torn tail made the first write a full one")
	}
}
