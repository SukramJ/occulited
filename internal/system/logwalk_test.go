package system

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// B-226: the boots of a walk over every boot - bootFolderRoot's running boot (RAM, its folder, the
// unsorted machine id's folder) and three earlier boots' folders whose headers say when they ran.
const (
	walkE1 = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1" // the oldest
	walkE2 = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	walkE3 = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3" // the newest earlier boot
	walkT0 = int64(1789000000)                  // seconds
)

// walkHeader is a journal file's header with its boot and the realtime span of its entries.
func walkHeader(boot string, head, tail int64) string {
	b := make([]byte, 272)
	copy(b, "LPKSHHRH")
	id, _ := hex.DecodeString(boot)
	copy(b[56:], id)
	binary.LittleEndian.PutUint64(b[88:], 272)
	binary.LittleEndian.PutUint64(b[184:], uint64(head*1e6))
	binary.LittleEndian.PutUint64(b[192:], uint64(tail*1e6))
	binary.LittleEndian.PutUint64(b[200:], 5e6)
	return string(b)
}

// walkRoot: E1 ran at T0+1000…2000 s, E2 at 3000…4000 (in two files), E3 at 5000…6000; the folder of
// tailEarlier from bootFolderRoot is gone.
func walkRoot(t *testing.T) Root {
	t.Helper()
	r := bootFolderRoot(t)
	if err := os.RemoveAll(r.join("media/usb2/journal/" + tailEarlier)); err != nil {
		t.Fatal(err)
	}
	putFile(t, r, "media/usb2/journal/"+walkE1+"/system@a.journal", walkHeader(walkE1, walkT0+1000, walkT0+2000))
	putFile(t, r, "media/usb2/journal/"+walkE2+"/system@a.journal", walkHeader(walkE2, walkT0+3000, walkT0+3500))
	putFile(t, r, "media/usb2/journal/"+walkE2+"/system@b.journal", walkHeader(walkE2, walkT0+3500, walkT0+4000))
	putFile(t, r, "media/usb2/journal/"+walkE3+"/system@a.journal", walkHeader(walkE3, walkT0+5000, walkT0+6000))
	return r
}

// walkGroupOf names the group a journalctl command line reads: the earlier boot whose folder it
// names, or "this" for the running boot's files.
func walkGroupOf(args []string) string {
	for _, b := range []string{walkE1, walkE2, walkE3} {
		if slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "/"+b+"/") }) {
			return b
		}
	}
	return "this"
}

// walkJournal is journalctl over walkRoot: each group holds have[group] entries, and a read answers
// the newest (or, with -n +N, the oldest) N of them - newest first with -r. It records the reads.
type walkJournal struct {
	have  map[string]int
	calls [][]string
	block string // a group whose read waits for the context to end
}

func (w *walkJournal) run(ctx context.Context, _ string, args ...string) ([]byte, error) {
	w.calls = append(w.calls, args)
	g := walkGroupOf(args)
	if g == w.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	n, head := w.have[g], false
	if i := slices.Index(args, "-n"); i >= 0 {
		v := args[i+1]
		head = strings.HasPrefix(v, "+")
		k, _ := strconv.Atoi(strings.TrimPrefix(v, "+"))
		n = min(n, k)
	}
	first := 0
	if !head {
		first = w.have[g] - n
	}
	var b strings.Builder
	idx := make([]int, 0, n)
	for i := first; i < first+n; i++ {
		idx = append(idx, i)
	}
	if slices.Contains(args, "-r") {
		slices.Reverse(idx)
	}
	base := map[string]int64{walkE1: 1000, walkE2: 3000, walkE3: 5000, "this": 7000}[g]
	boot := g
	if g == "this" {
		boot = tailBoot
	}
	for _, i := range idx {
		fmt.Fprintf(&b, `{"MESSAGE":"%s-%d","__REALTIME_TIMESTAMP":"%d","__CURSOR":"s=1;i=%d;b=%s;m=1;t=1;x=1"}`+"\n", g[:4], i, (walkT0+base+int64(i))*1e6, i, boot)
	}
	return []byte(b.String()), nil
}

// messages are the lines' messages, as the fake writes them ("<group>-<i>").
func messages(lines []LogLine) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l.Message)
	}
	return out
}

// reads says which group each call read and with which -n.
func (w *walkJournal) reads() []string {
	var out []string
	for _, a := range w.calls {
		s := walkGroupOf(a)[:4]
		if i := slices.Index(a, "-n"); i >= 0 {
			s += " " + a[i+1]
		}
		for _, x := range a {
			if strings.HasPrefix(x, "--after-cursor=") {
				s += " cursor"
				if slices.Contains(a, "-r") {
					s += " -r"
				}
			}
		}
		out = append(out, s)
	}
	return out
}

func TestJournalWalkGroups(t *testing.T) {
	r := walkRoot(t)
	j := JournalLog{Root: r}
	g := j.walkGroups(LogQuery{})
	var boots []string
	for _, x := range g {
		boots = append(boots, x.boot)
	}
	if !slices.Equal(boots, []string{"", walkE3, walkE2, walkE1}) {
		t.Fatalf("order %v", boots)
	}
	sorted := func(a []string) []string { a = slices.Clone(a); slices.Sort(a); return a }
	if got := sorted(g[0].files); !slices.Equal(got, sorted([]string{argRAMClosed, argRAMActive, argThisBoot, argUnsorted})) {
		t.Errorf("the running boot's group: %v", got)
	}
	if len(g[2].files) != 2 || !g[2].known || !g[2].head.Equal(time.Unix(walkT0+3000, 0)) || !g[2].tail.Equal(time.Unix(walkT0+4000, 0)) {
		t.Errorf("E2: %+v", g[2])
	}
	// one boot, the kernel's log, following: one journalctl as before
	for _, q := range []LogQuery{{Boot: "0"}, {Boot: walkE2}, {Kernel: true}, {Follow: true}} {
		if j.walkGroups(q) != nil {
			t.Errorf("%+v walks", q)
		}
	}
	// a folder whose header cannot be read: last, and never skipped by a time range
	putFile(t, r, "media/usb2/journal/"+walkE1+"/system@z.journal", "not a journal file")
	g = j.walkGroups(LogQuery{})
	if last := g[len(g)-1]; last.boot != walkE1 || last.known {
		t.Errorf("an unreadable header: %+v", last)
	}
	// no earlier boot's folder: no walk
	for _, b := range []string{walkE1, walkE2, walkE3} {
		if err := os.RemoveAll(r.join("media/usb2/journal/" + b)); err != nil {
			t.Fatal(err)
		}
	}
	if j.walkGroups(LogQuery{}) != nil {
		t.Error("walks with the running boot alone")
	}
	if (JournalLog{}).walkGroups(LogQuery{}) != nil {
		t.Error("walks without a root")
	}
}

// The newest page: the running boot's files alone when they fill it, the earlier boots newest first
// while they do not - each asked for what the page still lacks.
func TestJournalWalkNewestPage(t *testing.T) {
	r := walkRoot(t)
	for _, tc := range []struct {
		name  string
		have  map[string]int
		limit int
		reads []string
		first string // the oldest line's message
		n     int
	}{
		{"full from this boot", map[string]int{"this": 300, walkE3: 50}, 201, []string{"this 201"}, "this-99", 201},
		{"two boots", map[string]int{"this": 150, walkE3: 100, walkE2: 100}, 201, []string{"this 201", "e3e3 51"}, "e3e3-49", 201},
		{"every boot, short", map[string]int{"this": 4, walkE3: 3, walkE2: 2, walkE1: 1}, 201, []string{"this 201", "e3e3 197", "e2e2 194", "e1e1 192"}, "e1e1-0", 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &walkJournal{have: tc.have}
			j := JournalLog{Root: r, Run: w.run}
			p, err := j.ReadPage(context.Background(), LogQuery{Limit: tc.limit, Unit: "rfd"})
			if err != nil || p.Cut {
				t.Fatalf("%v cut %v", err, p.Cut)
			}
			if got := w.reads(); !slices.Equal(got, tc.reads) {
				t.Errorf("reads %v, want %v", got, tc.reads)
			}
			if len(p.Lines) != tc.n || p.Lines[0].Message != tc.first {
				t.Errorf("%d lines, first %q", len(p.Lines), p.Lines[0].Message)
			}
			// oldest first across the boots
			for i := 1; i < len(p.Lines); i++ {
				if p.Lines[i].Timestamp < p.Lines[i-1].Timestamp {
					t.Fatalf("out of order at %d: %v", i, messages(p.Lines))
				}
			}
			for _, a := range w.calls {
				if !slices.Contains(a, "-u") || slices.ContainsFunc(a, func(s string) bool { return strings.HasPrefix(s, "--boot") }) {
					t.Errorf("a read without the filter, or with a boot: %v", a)
				}
			}
		})
	}
}

// Older pages by cursor start in the cursor's boot and read on into the boots before it; newer
// pages and the oldest page walk the other way.
func TestJournalWalkByCursor(t *testing.T) {
	r := walkRoot(t)
	have := map[string]int{"this": 10, walkE3: 10, walkE2: 10, walkE1: 10}
	cur := func(boot string) string { return "s=1;i=5;b=" + boot + ";m=1;t=1;x=1" }
	for _, tc := range []struct {
		name  string
		q     LogQuery
		reads []string
		want  []string // the first and the last line
	}{
		{"before, in an earlier boot", LogQuery{Limit: 15, Before: cur(walkE2)}, []string{"e2e2 15 cursor -r", "e1e1 5"}, []string{"e1e1-5", "e2e2-9"}},
		{"before, in this boot", LogQuery{Limit: 15, Before: cur(tailBoot)}, []string{"this 15 cursor -r", "e3e3 5"}, []string{"e3e3-5", "this-9"}},
		{"before, a boot without a folder", LogQuery{Limit: 15, Before: cur("99999999999999999999999999999999")}, []string{"this 15 cursor -r", "e3e3 5"}, []string{"e3e3-5", "this-9"}},
		{"after, in an earlier boot", LogQuery{Limit: 25, After: cur(walkE2)}, []string{"e2e2 25 cursor", "e3e3 +15", "this +5"}, []string{"e2e2-0", "this-4"}},
		{"the oldest page", LogQuery{Limit: 15, Head: true}, []string{"e1e1 +15", "e2e2 +5"}, []string{"e1e1-0", "e2e2-4"}},
		{"after, in this boot", LogQuery{Limit: 25, After: cur(tailBoot)}, []string{"this 25 cursor"}, []string{"this-0", "this-9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &walkJournal{have: have}
			j := JournalLog{Root: r, Run: w.run}
			p, err := j.ReadPage(context.Background(), tc.q)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.reads(); !slices.Equal(got, tc.reads) {
				t.Errorf("reads %v, want %v", got, tc.reads)
			}
			m := messages(p.Lines)
			if len(m) == 0 || m[0] != tc.want[0] || m[len(m)-1] != tc.want[1] {
				t.Errorf("lines %v", m)
			}
		})
	}
	if cursorBoot("s=1;i=2") != "" || cursorBoot("b=xyz;s=1") != "" || cursorBoot(cur(walkE1)) != walkE1 {
		t.Error("cursorBoot")
	}
}

// A boot wholly outside the time range is not opened.
func TestJournalWalkTimeRange(t *testing.T) {
	r := walkRoot(t)
	now := time.Unix(walkT0+7000, 0)
	have := map[string]int{"this": 1, walkE3: 1, walkE2: 1, walkE1: 1}
	for _, tc := range []struct {
		q     LogQuery
		reads []string
	}{
		{LogQuery{Limit: 10, Since: "@" + strconv.FormatInt(walkT0+3800, 10)}, []string{"this 10", "e3e3 9", "e2e2 8"}},
		{LogQuery{Limit: 10, Since: "-1h"}, []string{"this 10", "e3e3 9", "e2e2 8"}}, // T0+3400…: E2's last entry at 4000 counts
		{LogQuery{Limit: 10, Since: "@" + strconv.FormatInt(walkT0+1500, 10), Until: "@" + strconv.FormatInt(walkT0+2500, 10)}, []string{"this 10", "e1e1 9"}},
		{LogQuery{Limit: 10, Head: true, Until: "@" + strconv.FormatInt(walkT0+3200, 10)}, []string{"e1e1 +10", "e2e2 +9", "this +8"}},
		{LogQuery{Limit: 10, Since: "2026-12-01 10:00"}, []string{"this 10", "e3e3 9", "e2e2 8", "e1e1 7"}}, // a form not read: every boot
	} {
		w := &walkJournal{have: have}
		j := JournalLog{Root: r, Run: w.run, Now: func() time.Time { return now }}
		if _, err := j.ReadPage(context.Background(), tc.q); err != nil {
			t.Fatal(err)
		}
		if got := w.reads(); !slices.Equal(got, tc.reads) {
			t.Errorf("%+v: reads %v, want %v", tc.q, got, tc.reads)
		}
	}
	// a folder whose header cannot be read is opened whatever the range
	putFile(t, r, "media/usb2/journal/"+walkE1+"/system@z.journal", "x")
	w := &walkJournal{have: have}
	j := JournalLog{Root: r, Run: w.run, Now: func() time.Time { return now }}
	if _, err := j.ReadPage(context.Background(), LogQuery{Limit: 10, Since: "@" + strconv.FormatInt(walkT0+5500, 10)}); err != nil {
		t.Fatal(err)
	}
	if got := w.reads(); !slices.Equal(got, []string{"this 10", "e3e3 9", "e1e1 8"}) {
		t.Errorf("unknown header: %v", got)
	}
}

// A walk that has lines and has taken walkBudget answers with them, Cut; the read's limit the same
// way, or - with no line yet - ErrLogTimeout.
func TestJournalWalkBudgetAndLimit(t *testing.T) {
	r := walkRoot(t)
	have := map[string]int{"this": 3, walkE3: 3, walkE2: 3, walkE1: 3}
	clock := time.Unix(walkT0+7000, 0)
	w := &walkJournal{have: have}
	j := JournalLog{Root: r, Now: func() time.Time { return clock }}
	j.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		clock = clock.Add(1500 * time.Millisecond)
		return w.run(ctx, name, args...)
	}
	p, err := j.ReadPage(context.Background(), LogQuery{Limit: 50})
	if err != nil || !p.Cut || len(p.Lines) != 6 || !slices.Equal(w.reads(), []string{"this 50", "e3e3 47"}) {
		t.Errorf("budget: %v cut %v, %d lines, reads %v", err, p.Cut, len(p.Lines), w.reads())
	}
	// no line yet: the walk goes on whatever it takes
	w = &walkJournal{have: map[string]int{walkE1: 2}}
	p, err = j.ReadPage(context.Background(), LogQuery{Limit: 50})
	if err != nil || p.Cut || len(p.Lines) != 2 || len(w.calls) != 4 {
		t.Errorf("no line yet: %v cut %v, %d lines, %d calls", err, p.Cut, len(p.Lines), len(w.calls))
	}
	// the last group read ends the walk without a cut
	w = &walkJournal{have: have}
	clock = time.Unix(walkT0+7000, 0)
	j.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if walkGroupOf(args) == walkE1 {
			clock = clock.Add(5 * time.Second)
		}
		return w.run(ctx, name, args...)
	}
	if p, err = j.ReadPage(context.Background(), LogQuery{Limit: 50}); err != nil || p.Cut || len(p.Lines) != 12 {
		t.Errorf("the last group: %v cut %v, %d lines", err, p.Cut, len(p.Lines))
	}

	old := logReadLimit
	logReadLimit = 50 * time.Millisecond
	t.Cleanup(func() { logReadLimit = old })
	w = &walkJournal{have: have, block: walkE2}
	j = JournalLog{Root: r, Run: w.run}
	p, err = j.ReadPage(context.Background(), LogQuery{Limit: 50})
	if err != nil || !p.Cut || len(p.Lines) != 6 {
		t.Errorf("the limit with lines: %v cut %v, %d lines", err, p.Cut, len(p.Lines))
	}
	w = &walkJournal{have: map[string]int{}, block: walkE2}
	j = JournalLog{Root: r, Run: w.run}
	if _, err = j.ReadPage(context.Background(), LogQuery{Limit: 50}); !errors.Is(err, ErrLogTimeout) {
		t.Errorf("the limit without a line: %v", err)
	}
	// one journalctl (no copies) at the limit: ErrLogTimeout too
	j = JournalLog{Run: func(ctx context.Context, _ string, _ ...string) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }}
	if _, err = j.ReadPage(context.Background(), LogQuery{Limit: 50}); !errors.Is(err, ErrLogTimeout) {
		t.Errorf("one read at the limit: %v", err)
	}
	// the request gone is not the read's limit
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = j.ReadPage(ctx, LogQuery{Limit: 50}); err == nil || errors.Is(err, ErrLogTimeout) {
		t.Errorf("request gone: %v", err)
	}
	// a group's read that fails otherwise fails the page
	j = JournalLog{Root: r, Run: func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("boom") }}
	if _, err = j.ReadPage(context.Background(), LogQuery{Limit: 50}); err == nil || errors.Is(err, ErrLogTimeout) {
		t.Errorf("a failure: %v", err)
	}
}

// A group's read that fails is tried once more with its files listed again (a copy may have moved
// a RAM file meanwhile).
func TestJournalWalkRetry(t *testing.T) {
	r := walkRoot(t)
	w := &walkJournal{have: map[string]int{"this": 1, walkE3: 1, walkE2: 1, walkE1: 1}}
	failed := map[string]bool{}
	j := JournalLog{Root: r, Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		g := walkGroupOf(args)
		if !failed[g] {
			failed[g] = true
			w.calls = append(w.calls, args)
			return nil, errors.New("gone")
		}
		return w.run(ctx, name, args...)
	}}
	p, err := j.ReadPage(context.Background(), LogQuery{Limit: 10})
	if err != nil || len(p.Lines) != 4 || len(w.calls) != 8 {
		t.Errorf("%v, %d lines, %d calls", err, len(p.Lines), len(w.calls))
	}
	if j.groupFiles(LogQuery{}, "nope") != nil {
		t.Error("a group that is not there")
	}
}

// The download walks the boots oldest first and leaves out those outside the range; a text that
// one boot does not hold is no failure.
func TestJournalExportWalk(t *testing.T) {
	r := walkRoot(t)
	var calls []string
	exit1 := exitOne(t)
	j := JournalLog{Root: r, Now: func() time.Time { return time.Unix(walkT0+7000, 0) }, Stream: func(_ context.Context, _ string, args ...string) (io.ReadCloser, error) {
		g := walkGroupOf(args)
		calls = append(calls, g[:4])
		f := &fakeStream{out: `{"MESSAGE":"` + g[:4] + `","__REALTIME_TIMESTAMP":"1789203930250771"}` + "\n"}
		if g == walkE2 {
			f.out, f.closeErr = "", exit1
		}
		return &fakeReadCloser{Reader: strings.NewReader(f.out), f: f}, nil
	}}
	var got []string
	emit := func(l LogLine) error { got = append(got, l.Message); return nil }
	if err := j.Export(context.Background(), LogQuery{Contains: "x"}, emit); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"e1e1", "e2e2", "e3e3", "this"}) || !slices.Equal(got, []string{"e1e1", "e3e3", "this"}) {
		t.Errorf("calls %v, lines %v", calls, got)
	}
	calls, got = nil, nil
	if err := j.Export(context.Background(), LogQuery{Since: "@" + strconv.FormatInt(walkT0+4500, 10)}, emit); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"e3e3", "this"}) {
		t.Errorf("range: %v", calls)
	}
	// without a text filter an exit of 1 stays a failure
	calls = nil
	if err := j.Export(context.Background(), LogQuery{}, emit); err == nil || !slices.Equal(calls, []string{"e1e1", "e2e2"}) {
		t.Errorf("failure: %v %v", err, calls)
	}
	// one boot: one journalctl
	calls = nil
	if err := j.Export(context.Background(), LogQuery{Boot: walkE3}, emit); err != nil || len(calls) != 1 {
		t.Errorf("one boot: %v %v", err, calls)
	}
}
