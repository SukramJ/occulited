package system

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// JournalTail asks one question about the running boot's journal again and again - its kernel
// errors, the ssh logins, a refused remount - and, with the journal's copies on a USB stick or a
// network share, reads each time only what came since the previous read (task 197). Until then
// every such read named the stick's every copy (sourceArgs): on a Pi 3 with ~420 files on its
// stick, the kernel errors every 5 minutes and the remount check every 30 s while a page polled read
// the stick at GB per hour under memory pressure.
//
// With copies on a stick or a share a read continues after the cursor of the entry the previous
// read ended on (journalctl --show-cursor, --after-cursor) and names the RAM journal's files only.
// The boot's folder of copies is named with them when the RAM journal may no longer hold what came
// after the cursor: at the first read, after a copy (JournalCopiesStamp: lite-journal-sync rewrites
// sync.state at every copy, and its limit runs inside the copy), and when a RAM file of the previous
// read is gone - a copy removes the files it copied from RAM before it writes sync.state, and
// journald drops the oldest when RAM is full. Without such copies - the journal in RAM, or on the
// userfs, where journalctl finds it by itself - every read is the whole boot, as before.
type JournalTail struct {
	mu      sync.Mutex
	key     string   // the root and boot the state below belongs to
	started bool     // a read with copies has been made for key
	cursor  string   // where the previous read ended
	stamp   string   // JournalCopiesStamp at the previous read
	ram     []string // the RAM journal's files at the previous read
}

// Read asks journalctl about the running boot: args are the question - its matches, -g, output
// options - without -b, files or a cursor; whole is added when the read is the whole boot without
// copies (a -n bound). run is a test's stand-in, nil runs journalctl. out holds the entries, one
// JSON line each. fresh says that out is the whole boot so far and what the caller gathered goes;
// otherwise out is what came since the previous read and is added to it. err is journalctl's: for a
// read of the whole boot the caller judges it as before (with -g, exit 1 is "no match"); a read
// with copies that fails leaves the state as it was, and the next read asks the same again.
func (t *JournalTail) Read(ctx context.Context, r Root, run Runner, args, whole []string) (out []byte, fresh bool, err error) {
	if run == nil {
		run = func(ctx context.Context, name string, a ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, a...).Output()
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := string(r) + "|" + r.BootID()
	if key != t.key {
		t.key, t.started, t.cursor, t.stamp, t.ram = key, false, "", "", nil
	}
	stamp := r.JournalCopiesStamp()
	if stamp == "" {
		// no copies to spare: the whole boot, as before task 197; copies that come later start over
		t.started, t.cursor, t.ram = false, "", nil
		a := append(append([]string{"-b"}, args...), whole...)
		out, err = run(ctx, "journalctl", a...)
		return out, true, err
	}
	grep := slices.Contains(args, "-g")
	var ram []string
	for try := 0; try < 2; try++ {
		ram = r.ramJournalFiles()
		files := fileArgs(r, ram)
		if !t.started || stamp != t.stamp || len(ram) == 0 || gone(t.ram, ram) {
			files = JournalFileArgs(r)
		}
		a := append(append([]string{"-b"}, args...), files...)
		if t.cursor != "" {
			a = append(a, "--after-cursor="+t.cursor)
		}
		a = append(a, "--show-cursor")
		out, err = run(ctx, "journalctl", a...)
		if err != nil && grep && exitCode(err) == 1 {
			err = nil // -g found nothing new; its cursor line still says where it got to
		}
		if err == nil || !namesFiles(files) {
			break
		}
		// a copy removed a named file from RAM between the listing and journalctl's start: once
		// more, listed again - and with the boot's folder, where the file is now
		stamp = r.JournalCopiesStamp()
	}
	if err != nil {
		return out, false, err
	}
	entries, cursor := splitCursor(out)
	fresh = !t.started
	t.started, t.stamp, t.ram = true, stamp, ram
	if cursor != "" {
		t.cursor = cursor
	}
	return entries, fresh, nil
}

// gone: a file of before is not in now.
func gone(before, now []string) bool {
	for _, f := range before {
		if !slices.Contains(now, f) {
			return true
		}
	}
	return false
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// splitCursor takes journalctl's "-- cursor: …" line (--show-cursor, after the entries) out of its
// answer: the entries, and the cursor of the last entry the read passed - with -g also one that did
// not match, so the next read goes on from there; "" when it passed none.
func splitCursor(out []byte) ([]byte, string) {
	var cursor string
	var b strings.Builder
	for _, line := range strings.Split(string(out), "\n") {
		if c, ok := strings.CutPrefix(line, "-- cursor: "); ok {
			cursor = strings.TrimSpace(c)
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return []byte(b.String()), cursor
}

// JournalCopiesStamp changes whenever the journal's copies on a USB stick or a network share may
// have: a copy ran (lite-journal-sync rewrites sync.state at every copy, and removes old copies in
// it), or the stick or the share came or went. "" without such copies (sourceArgs is nil then).
func (r Root) JournalCopiesStamp() string {
	if r == "" {
		return ""
	}
	dir := r.JournalStickDir()
	if dir == "" {
		return ""
	}
	st, err := os.Stat(r.join(journalStateDir + "/sync.state"))
	if err != nil {
		return dir
	}
	return dir + "|" + st.ModTime().UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(st.Size(), 10)
}

// ReadNew is Read for a question about the running boot that is asked again and again (task 197):
// with the copies on a stick or a share it reads only what came since the previous read (t), to be
// added to what the reads before gave; fresh says the lines are the whole boot so far - its newest
// q.Limit - and replace them. q.Boot, the page and following are not looked at.
func (j JournalLog) ReadNew(t *JournalTail, q LogQuery) (lines []LogLine, fresh bool, err error) {
	if q.Limit <= 0 {
		q.Limit = 500
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	args := append(append([]string{"-o", "json", "--no-pager", "-q"}, j.filterArgs(q)...), j.matchArgs(q)...)
	out, fresh, err := t.Read(ctx, j.Root, j.Run, args, []string{"-n", strconv.Itoa(q.Limit)})
	if err != nil && !noMatchExit(q, out, err) {
		return nil, false, fmt.Errorf("journalctl: %w", err)
	}
	lines = []LogLine{}
	place := j.kernelClock(ctx)
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if l, ok := parseJournalLine(sc.Bytes(), place); ok {
			lines = append(lines, l)
		}
	}
	if q.Contains != "" && newestFirst(lines) {
		slices.Reverse(lines) // as Read: systemd 258 answers -g with -n newest first
	}
	return lines, fresh, nil
}
