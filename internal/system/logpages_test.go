package system

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// task 178: the Log page's pages - before a cursor, after one, and the head of the boot - as
// journalctl arguments, and a page read backwards comes out oldest first like every other.
func TestJournalPageArgs(t *testing.T) {
	const c = "s=9458690b39c1457da2aa4bd978f42ffc;i=1bce;b=86da27f4a9904b46ae125e7a8a13bcd0;m=1326307da;t=65ca3835ab563;x=a20fc6b404ad791d"
	j := JournalLog{}
	for _, tc := range []struct {
		q    LogQuery
		want string
	}{
		{LogQuery{Limit: 1001, Before: c, Unit: "rfd"}, "-o json --no-pager -q " + JournalFieldsArg + " -n 1001 -r --after-cursor=" + c + " -u rfd.service"},
		{LogQuery{Limit: 1001, After: c}, "-o json --no-pager -q " + JournalFieldsArg + " -n 1001 --after-cursor=" + c},
		{LogQuery{Limit: 1001, Head: true, Boot: "0"}, "-o json --no-pager -q " + JournalFieldsArg + " -n +1001 --boot=0"},
		// following after a cursor replays the entries since it; -n 0 stays, so nothing else is
		{LogQuery{Limit: 0, Follow: true, After: c}, "-o json --no-pager -q " + JournalFieldsArg + " -n 0 --after-cursor=" + c + " -f"},
		// following takes neither a page backwards nor the head
		{LogQuery{Limit: 0, Follow: true, Before: c, Head: true}, "-o json --no-pager -q " + JournalFieldsArg + " -n 0 -f"},
	} {
		if got := strings.Join(j.args(tc.q), " "); got != tc.want {
			t.Errorf("%+v:\n got %s\nwant %s", tc.q, got, tc.want)
		}
	}
}

func TestJournalPageBeforeIsOldestFirst(t *testing.T) {
	// journalctl -r prints the newest first; the page must come out oldest first
	j := JournalLog{Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		return []byte(`{"__CURSOR":"s=1;i=3","__REALTIME_TIMESTAMP":"1757350803000000","MESSAGE":"third","SYSLOG_IDENTIFIER":"rfd","PRIORITY":"6"}
{"__CURSOR":"s=1;i=2","__REALTIME_TIMESTAMP":"1757350802000000","MESSAGE":"second","SYSLOG_IDENTIFIER":"rfd","PRIORITY":"6"}
`), nil
	}}
	lines, err := j.Read(LogQuery{Limit: 2, Before: "s=1;i=4"})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || lines[0].Cursor != "s=1;i=2" || lines[1].Cursor != "s=1;i=3" {
		t.Errorf("%+v", lines)
	}
}

// occulited task 158: systemd 258's journalctl answers -g with -n newest first; a text-filtered
// read comes out oldest first like every other, and one already in order stays as it is.
func TestJournalGrepIsOldestFirst(t *testing.T) {
	newest := `{"__CURSOR":"s=1;i=3","__REALTIME_TIMESTAMP":"1757350803000000","MESSAGE":"included","PRIORITY":"6"}
{"__CURSOR":"s=1;i=2","__REALTIME_TIMESTAMP":"1757350802000000","MESSAGE":"asked","PRIORITY":"6"}
`
	oldest := `{"__CURSOR":"s=1;i=2","__REALTIME_TIMESTAMP":"1757350802000000","MESSAGE":"asked","PRIORITY":"6"}
{"__CURSOR":"s=1;i=3","__REALTIME_TIMESTAMP":"1757350803000000","MESSAGE":"included","PRIORITY":"6"}
`
	for _, tc := range []struct {
		name, out string
		q         LogQuery
		want      string
	}{
		{"grep, newest first", newest, LogQuery{Limit: 500, Contains: "asked|included"}, "asked included"},
		{"grep, oldest first", oldest, LogQuery{Limit: 500, Contains: "asked|included"}, "asked included"},
		// without a text filter journalctl's order is kept
		{"no grep", newest, LogQuery{Limit: 500}, "included asked"},
	} {
		j := JournalLog{Run: func(context.Context, string, ...string) ([]byte, error) { return []byte(tc.out), nil }}
		lines, err := j.Read(tc.q)
		var got []string
		for _, l := range lines {
			got = append(got, l.Message)
		}
		if err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %v %v, want %s", tc.name, err, got, tc.want)
		}
	}
}

// B-223: every journalctl -o json whose entries parseJournalLine reads names the fields it reads,
// and an entry of those fields alone still gives the whole line.
func TestJournalReadsNameTheirFields(t *testing.T) {
	j := JournalLog{}
	for _, q := range []LogQuery{{Limit: 201, Unit: "rfd"}, {Follow: true}, {Kernel: true, Limit: 5}, {}} {
		if args := j.args(q); !slices.Contains(args, JournalFieldsArg) {
			t.Errorf("%+v: %v", q, args)
		}
	}
	entry := map[string]string{"__CURSOR": "s=1;i=2", "__REALTIME_TIMESTAMP": "1789203930250771", "__MONOTONIC_TIMESTAMP": "77", "_BOOT_ID": "4c1d2a6b0e8f4a2b9c3d5e7f8a1b2c3d"}
	for _, f := range strings.Split(strings.TrimPrefix(JournalFieldsArg, "--output-fields="), ",") {
		entry[f] = map[string]string{"PRIORITY": "4", "_PID": "688", "_SOURCE_MONOTONIC_TIMESTAMP": "42", "_SYSTEMD_UNIT": "rfd.service"}[f]
		if entry[f] == "" {
			entry[f] = "v-" + f
		}
	}
	b, _ := json.Marshal(entry)
	l, ok := ParseJournalLine(b)
	want := LogLine{Message: "v-MESSAGE", Host: "v-_HOSTNAME", Unit: "rfd", Tag: "v-SYSLOG_IDENTIFIER", Severity: "warning", PID: 688, Facility: "v-SYSLOG_FACILITY", Area: "v-OCCULITED_AREA", MonotonicUS: 42, Cursor: "s=1;i=2"}
	want.Time, want.Timestamp = l.Time, l.Timestamp
	if !ok || l != want || l.Timestamp == "" {
		t.Errorf("got  %+v\nwant %+v", l, want)
	}
	// _COMM stands in where an entry has no SYSLOG_IDENTIFIER
	delete(entry, "SYSLOG_IDENTIFIER")
	b, _ = json.Marshal(entry)
	if l, _ := ParseJournalLine(b); l.Tag != "v-_COMM" {
		t.Errorf("tag %q", l.Tag)
	}
}

// B-223: a read ends with its context.
func TestJournalReadContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	j := JournalLog{Run: func(c context.Context, _ string, _ ...string) ([]byte, error) {
		cancel()
		<-c.Done()
		return nil, c.Err()
	}}
	if _, err := j.ReadContext(ctx, LogQuery{Unit: "rfd"}); err == nil || !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
}
