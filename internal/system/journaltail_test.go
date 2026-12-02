package system

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	tailBoot    = "4c0ffee04c0ffee04c0ffee04c0ffee0"
	tailEarlier = "11111111111111111111111111111111"
	tailMID     = "0123456789abcdef0123456789abcdef"
)

// bootFolderRoot: ram-sync to a stick, this boot's id and the machine id known, two RAM files, the
// copies of this boot, of an earlier one and a file not yet sorted out of the machine id's folder.
func bootFolderRoot(t *testing.T) Root {
	t.Helper()
	r := stickRoot(t, "STORAGE=ram-sync\nTARGET=usb:LOGSTICK/journal\n", "rw")
	putFile(t, r, "proc/sys/kernel/random/boot_id", "4c0ffee0-4c0f-fee0-4c0f-fee04c0ffee0\n")
	putFile(t, r, "etc/machine-id", tailMID+"\n")
	putFile(t, r, "run/log/journal/"+tailMID+"/system.journal", "x")
	putFile(t, r, "run/log/journal/"+tailMID+"/system@a-3-3.journal", "x")
	putFile(t, r, "media/usb2/journal/"+tailBoot+"/system@a-2-2.journal", "c")
	putFile(t, r, "media/usb2/journal/"+tailEarlier+"/system@a-1-1.journal", "c")
	putFile(t, r, "media/usb2/journal/"+tailMID+"/system@old-0-0.journal", "c")
	putFile(t, r, "media/usb2/journal/.occu-sync.state", "x")
	return r
}

var (
	argRAMActive  = "--file=/run/log/journal/" + tailMID + "/system.journal"
	argRAMClosed  = "--file=/run/log/journal/" + tailMID + "/system@a-3-3.journal"
	argThisBoot   = "--file=/media/usb2/journal/" + tailBoot + "/system@a-2-2.journal"
	argEarlier    = "--file=/media/usb2/journal/" + tailEarlier + "/system@a-1-1.journal"
	argUnsorted   = "--file=/media/usb2/journal/" + tailMID + "/system@old-0-0.journal"
	argAllSources = []string{argRAMClosed, argRAMActive, argEarlier, argThisBoot, argUnsorted}
)

// Task 197: a read of one boot names that boot's folder only - with the RAM journal for the running
// boot and a folder that is not a boot's; a read over every boot names everything.
func TestJournalSourceArgsForBoot(t *testing.T) {
	r := bootFolderRoot(t)
	j := JournalLog{Root: r}
	sorted := func(a []string) []string { a = slices.Clone(a); slices.Sort(a); return a }
	all := sorted(argAllSources)
	for _, tc := range []struct {
		boot string
		want []string
	}{
		{"", all},
		{"-1", all}, // an offset nobody resolved: every boot, as before
		{"0", sorted([]string{argRAMClosed, argRAMActive, argThisBoot, argUnsorted})},
		{tailBoot, sorted([]string{argRAMClosed, argRAMActive, argThisBoot, argUnsorted})},
		{"4C0FFEE0-4C0F-FEE0-4C0F-FEE04C0FFEE0", sorted([]string{argRAMClosed, argRAMActive, argThisBoot, argUnsorted})},
		{tailEarlier, sorted([]string{argEarlier, argUnsorted})},
		{"22222222222222222222222222222222", sorted([]string{argUnsorted})},
	} {
		if got := sorted(j.sourceArgsFor(tc.boot)); !slices.Equal(got, tc.want) {
			t.Errorf("boot %q: %v, want %v", tc.boot, got, tc.want)
		}
	}
	if got := sorted(j.sourceArgs()); !slices.Equal(got, all) {
		t.Errorf("sourceArgs: %v", got)
	}
	if got := JournalFileArgs(r); slices.Contains(got, argEarlier) || !slices.Contains(got, argThisBoot) || !slices.Contains(got, argRAMActive) {
		t.Errorf("JournalFileArgs: %v", got)
	}
	// the Log page: one boot, the kernel's log of this boot, every boot
	if a := j.args(LogQuery{Boot: tailEarlier}); slices.Contains(a, argThisBoot) || !slices.Contains(a, argEarlier) {
		t.Errorf("one earlier boot: %v", a)
	}
	if a := j.args(LogQuery{Kernel: true}); slices.Contains(a, argEarlier) || !slices.Contains(a, argThisBoot) {
		t.Errorf("kernel log: %v", a)
	}
	if a := j.args(LogQuery{}); !slices.Contains(a, argEarlier) || !slices.Contains(a, argThisBoot) {
		t.Errorf("every boot: %v", a)
	}
	// an earlier boot's start reads that boot's folder
	var got []string
	j.Run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		got = args
		return nil, nil
	}
	j.BootStart(context.Background(), tailEarlier)
	if !slices.Contains(got, argEarlier) || slices.Contains(got, argThisBoot) || slices.Contains(got, argRAMActive) {
		t.Errorf("boot start: %v", got)
	}
	// the sorted folders only: the machine id's folder is gone
	if err := os.RemoveAll(r.join("media/usb2/journal/" + tailMID)); err != nil {
		t.Fatal(err)
	}
	if got := sorted(j.sourceArgsFor(tailEarlier)); !slices.Equal(got, []string{argEarlier}) {
		t.Errorf("sorted, earlier boot: %v", got)
	}
	// no copy at all on the stick: the default places, as before
	if err := os.RemoveAll(r.join("media/usb2/journal")); err != nil {
		t.Fatal(err)
	}
	if got := j.sourceArgsFor("0"); got != nil {
		t.Errorf("no copies: %v", got)
	}
}

func TestJournalCopiesStamp(t *testing.T) {
	r := bootFolderRoot(t)
	s0 := r.JournalCopiesStamp()
	if s0 != "/media/usb2/journal" {
		t.Errorf("before a copy: %q", s0)
	}
	putFile(t, r, "run/occu-journal/sync.state", "LAST_SYNC=1\n")
	s1 := r.JournalCopiesStamp()
	if s1 == s0 || !strings.HasPrefix(s1, "/media/usb2/journal|") {
		t.Errorf("after a copy: %q", s1)
	}
	putFile(t, r, "run/occu-journal/sync.state", "LAST_SYNC=12\n")
	if s2 := r.JournalCopiesStamp(); s2 == s1 {
		t.Errorf("another copy, the same stamp %q", s2)
	}
	putFile(t, r, "proc/mounts", "/dev/sda1 /media/usb1 vfat rw 0 0\n")
	if s := r.JournalCopiesStamp(); s != "" {
		t.Errorf("stick pulled: %q", s)
	}
	if s := Root("").JournalCopiesStamp(); s != "" {
		t.Errorf("no root: %q", s)
	}
}

// exitOne is a real exit status 1, as journalctl -g answers when nothing matched.
func exitOne(t *testing.T) error {
	t.Helper()
	err := exec.Command("sh", "-c", "exit 1").Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("no exit error: %v", err)
	}
	return err
}

// Task 197: with copies on a stick a read goes on after the previous one's cursor, from RAM - the
// boot's folder only at the first read, after a copy and when a RAM file is gone.
func TestJournalTail(t *testing.T) {
	r := bootFolderRoot(t)
	var calls [][]string
	answer := "{\"MESSAGE\":\"a\"}\n-- cursor: s=1;i=1\n"
	var fail error
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "journalctl" {
			t.Errorf("ran %s", name)
		}
		calls = append(calls, args)
		return []byte(answer), fail
	}
	var tail JournalTail
	q := []string{"-k", "-p", "3", "-o", "json"}
	last := func() []string { return calls[len(calls)-1] }

	out, fresh, err := tail.Read(context.Background(), r, run, q, []string{"-n", "5000"})
	if err != nil || !fresh || string(out) != "{\"MESSAGE\":\"a\"}\n" {
		t.Fatalf("first read: %q %v %v", out, fresh, err)
	}
	a := last()
	if a[0] != "-b" || !slices.Contains(a, argThisBoot) || !slices.Contains(a, argRAMActive) || slices.Contains(a, argEarlier) ||
		!slices.Contains(a, "--show-cursor") || slices.Contains(a, "-n") || slices.ContainsFunc(a, func(s string) bool { return strings.HasPrefix(s, "--after-cursor") }) {
		t.Errorf("first read: %v", a)
	}

	// the next: RAM only, after the cursor
	answer = "{\"MESSAGE\":\"b\"}\n-- cursor: s=1;i=2\n"
	out, fresh, err = tail.Read(context.Background(), r, run, q, nil)
	if err != nil || fresh || string(out) != "{\"MESSAGE\":\"b\"}\n" {
		t.Fatalf("second read: %q %v %v", out, fresh, err)
	}
	if a = last(); slices.Contains(a, argThisBoot) || !slices.Contains(a, argRAMActive) || !slices.Contains(a, "--after-cursor=s=1;i=1") {
		t.Errorf("second read: %v", a)
	}

	// nothing new: no cursor line, the cursor stays
	answer = ""
	if _, _, err = tail.Read(context.Background(), r, run, q, nil); err != nil {
		t.Fatal(err)
	}
	if a = last(); !slices.Contains(a, "--after-cursor=s=1;i=2") {
		t.Errorf("third read: %v", a)
	}
	if _, _, err = tail.Read(context.Background(), r, run, q, nil); err != nil || !slices.Contains(last(), "--after-cursor=s=1;i=2") {
		t.Errorf("the cursor did not stay: %v %v", last(), err)
	}

	// a copy ran: the boot's folder again
	putFile(t, r, "run/occu-journal/sync.state", "LAST_SYNC=1\n")
	tail.Read(context.Background(), r, run, q, nil)
	if a = last(); !slices.Contains(a, argThisBoot) || !slices.Contains(a, "--after-cursor=s=1;i=2") {
		t.Errorf("after a copy: %v", a)
	}
	tail.Read(context.Background(), r, run, q, nil)
	if slices.Contains(last(), argThisBoot) {
		t.Errorf("the copy counted twice: %v", last())
	}

	// a RAM file is gone (a copy that has not written sync.state yet): the boot's folder again
	if err := os.Remove(r.join("run/log/journal/" + tailMID + "/system@a-3-3.journal")); err != nil {
		t.Fatal(err)
	}
	tail.Read(context.Background(), r, run, q, nil)
	if !slices.Contains(last(), argThisBoot) {
		t.Errorf("a RAM file gone: %v", last())
	}

	// -g that finds nothing: exit 1, still the cursor of where it got to
	answer, fail = "-- cursor: s=1;i=9\n", exitOne(t)
	out, _, err = tail.Read(context.Background(), r, run, []string{"-g", "x"}, nil)
	if err != nil || len(out) != 0 {
		t.Errorf("-g without a match: %q %v", out, err)
	}
	// a failure: tried once more (the files were named), the state stays
	answer, fail = "", errors.New("boom")
	n := len(calls)
	if _, _, err = tail.Read(context.Background(), r, run, q, nil); err == nil || len(calls) != n+2 {
		t.Errorf("failure: %v, %d calls", err, len(calls)-n)
	}
	fail = nil
	tail.Read(context.Background(), r, run, q, nil)
	if !slices.Contains(last(), "--after-cursor=s=1;i=9") {
		t.Errorf("after the failure: %v", last())
	}

	// another boot: from the start
	putFile(t, r, "proc/sys/kernel/random/boot_id", "22222222-2222-2222-2222-222222222222\n")
	_, fresh, _ = tail.Read(context.Background(), r, run, q, nil)
	if !fresh || slices.ContainsFunc(last(), func(s string) bool { return strings.HasPrefix(s, "--after-cursor") }) {
		t.Errorf("a new boot: fresh %v %v", fresh, last())
	}

	// the stick pulled: the whole boot from the default places, every time, with the whole-boot bound
	putFile(t, r, "proc/mounts", "/dev/sda1 /media/usb1 vfat rw 0 0\n")
	for i := 0; i < 2; i++ {
		_, fresh, _ = tail.Read(context.Background(), r, run, q, []string{"-n", "5000"})
		a = last()
		if !fresh || namesFiles(a) || slices.Contains(a, "--show-cursor") || !slices.Contains(a, "5000") || a[0] != "-b" {
			t.Errorf("no stick: fresh %v %v", fresh, a)
		}
	}
	// and back: from the start again
	putFile(t, r, "proc/mounts", "/dev/root / ext4 ro 0 0\n/dev/sdb1 /media/usb2 vfat rw 0 0\n")
	_, fresh, _ = tail.Read(context.Background(), r, run, q, nil)
	if !fresh || !namesFiles(last()) {
		t.Errorf("the stick back: fresh %v %v", fresh, last())
	}
}

// The readers of this boot gather what the tail reads: the logins and the refused remounts grow,
// a new boot starts over.
func TestJournalTailReaders(t *testing.T) {
	r := bootFolderRoot(t)
	line := func(pid, user string) string {
		return `{"MESSAGE":"Accepted publickey for ` + user + ` from 10.0.0.2 port 5000 ssh2: ED25519 SHA256:abc","_PID":"` + pid + `","__REALTIME_TIMESTAMP":"1789236000000000"}` + "\n"
	}
	answer := line("100", "root") + "-- cursor: s=1;i=1\n"
	run := func(context.Context, string, ...string) ([]byte, error) { return []byte(answer), nil }
	if l := r.sshLogins(context.Background(), run); len(l) != 1 || l[100].User != "root" {
		t.Fatalf("first logins: %v", l)
	}
	answer = line("200", "admin") + "-- cursor: s=1;i=2\n"
	if l := r.sshLogins(context.Background(), run); len(l) != 2 || l[200].User != "admin" || l[100].User != "root" {
		t.Errorf("logins gathered: %v", l)
	}

	a := NewSystemdAddons(r, SystemdServices{Root: r, Run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil }})
	reply := `{"_SYSTEMD_UNIT":"addon-hb.service"}` + "\n-- cursor: s=1;i=1\n"
	a.Journalctl = func(context.Context, ...string) ([]byte, error) { return []byte(reply), nil }
	if got := a.RemountRefused(context.Background()); !got["hb"] {
		t.Fatalf("first check: %v", got)
	}
	reply = `{"_SYSTEMD_UNIT":"addon-x.service"}` + "\n-- cursor: s=1;i=2\n"
	a.remount.at = time.Now().Add(-remountCacheTTL - time.Second)
	if got := a.RemountRefused(context.Background()); !got["hb"] || !got["x"] {
		t.Errorf("remounts gathered: %v", got)
	}

	s := &Storage{Root: r, Systemd: true, kernelRun: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"MESSAGE":"mmcblk0: error -110","__REALTIME_TIMESTAMP":"1789236000000000"}` + "\n-- cursor: s=1;i=1\n"), nil
	}}
	for i := 1; i <= 2; i++ {
		lines, err := s.readKernelLog(context.Background())
		if err != nil || len(lines) != i {
			t.Errorf("kernel scan %d: %d lines %v", i, len(lines), err)
		}
	}
}

// Task 197: TARGET_MAX_BOOTS, the limit by boots on a stick or a share; refused on the userfs.
func TestJournalTargetMaxBoots(t *testing.T) {
	r := stickRoot(t, "", "rw")
	c, err := r.SetJournalConfig(JournalConfig{Storage: "ram-sync", Target: "usb:LOGSTICK/journal", TargetMaxBoots: " 12 "})
	if err != nil {
		t.Fatal(err)
	}
	if b := readFile(r.join(journalConfig)); !strings.Contains(b, "TARGET_MAX_BOOTS=12\n") || c.TargetMaxBoots != "12" {
		t.Errorf("file %q, answer %q", b, c.TargetMaxBoots)
	}
	if c.TargetMaxUseDefault == "" {
		t.Errorf("no size default beside it")
	}
	c, err = r.SetJournalConfig(JournalConfig{Storage: "ram-sync", Target: "share:nas/journal", TargetMaxBoots: "3"})
	if err != nil || c.TargetMaxBoots != "3" {
		t.Errorf("share: %v %q", err, c.TargetMaxBoots)
	}
	// cleared: no line left
	if _, err = r.SetJournalConfig(JournalConfig{Storage: "ram-sync", Target: "usb:LOGSTICK/journal"}); err != nil {
		t.Fatal(err)
	}
	if b := readFile(r.join(journalConfig)); strings.Contains(b, "TARGET_MAX_BOOTS") {
		t.Errorf("cleared: %q", b)
	}
	for _, tc := range []JournalConfig{
		{Storage: "ram-sync", Target: "usb:LOGSTICK/journal", TargetMaxBoots: "0"},
		{Storage: "ram-sync", Target: "usb:LOGSTICK/journal", TargetMaxBoots: "10000"},
		{Storage: "ram-sync", Target: "usb:LOGSTICK/journal", TargetMaxBoots: "five"},
		{Storage: "ram-sync", Target: "userfs", TargetMaxBoots: "5"},
		{Storage: "ram-sync", TargetMaxBoots: "5"},
	} {
		if _, err := r.SetJournalConfig(tc); err == nil {
			t.Errorf("taken: %+v", tc)
		}
	}
}

// Task 197: the setting alone (the warnings' tick) does not walk the stick's folders; the Journal
// panel's view does.
func TestJournalSettingDoesNotWalkTheStick(t *testing.T) {
	r := bootFolderRoot(t)
	if c := r.ReadJournalSetting(); c.TargetUsage != nil || c.TargetOldest != nil || c.TargetPath != "/media/usb2/journal" || c.Effective != JournalRAMSync {
		t.Errorf("setting: usage %v oldest %v path %q effective %q", c.TargetUsage, c.TargetOldest, c.TargetPath, c.Effective)
	}
	if c := r.ReadJournalConfig(); c.TargetUsage == nil {
		t.Errorf("view without the usage")
	}
}

// Task 197: the boot list reads an earlier boot's folder once while it stays the same; the rest
// (RAM, the running boot, unsorted copies) every time; the rows are merged and numbered.
func TestJournalBootsByFolder(t *testing.T) {
	r := bootFolderRoot(t)
	putFile(t, r, "media/usb2/journal/"+tailEarlier+"/system@a-1-2.journal", "c")
	const second = "22222222222222222222222222222222"
	putFile(t, r, "media/usb2/journal/"+second+"/system@a-5-5.journal", "c")
	row := func(id string, first, last int64) string {
		return `{"index":0,"boot_id":"` + id + `","first_entry":` + strconv.FormatInt(first, 10) + `,"last_entry":` + strconv.FormatInt(last, 10) + `}`
	}
	var calls [][]string
	j := JournalLog{Root: r, Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		switch {
		case slices.Contains(args, argEarlier):
			return []byte("[" + row(tailEarlier, 1757000000000000, 1757100000000000) + "]"), nil
		case slices.ContainsFunc(args, func(s string) bool { return strings.Contains(s, second) }):
			return []byte("[" + row(second, 1757200000000000, 1757300000000000) + "]"), nil
		}
		// the rest: the running boot, and the unsorted file of the earlier boot as well
		return []byte("[" + row(tailEarlier, 1756900000000000, 1757050000000000) + "," + row(tailBoot, 1757400000000000, 1757500000000000) + "]"), nil
	}}
	boots, err := j.Boots(context.Background())
	if err != nil || len(calls) != 3 || len(boots) != 3 {
		t.Fatalf("first: %v %d calls %+v", err, len(calls), boots)
	}
	if boots[0].BootID != tailEarlier || boots[0].Index != -2 || boots[1].BootID != second || boots[1].Index != -1 || boots[2].BootID != tailBoot || boots[2].Index != 0 {
		t.Errorf("order and numbers: %+v", boots)
	}
	if boots[0].First != time.UnixMicro(1756900000000000).Format(time.RFC3339) || boots[0].Last != time.UnixMicro(1757100000000000).Format(time.RFC3339) {
		t.Errorf("merged span: %+v", boots[0])
	}
	for _, c := range calls {
		if slices.Contains(c, argEarlier) && slices.Contains(c, argThisBoot) {
			t.Errorf("an earlier boot read with the running one: %v", c)
		}
	}
	// unchanged folders: the rest only
	calls = nil
	if _, err := j.Boots(context.Background()); err != nil || len(calls) != 1 || slices.Contains(calls[0], argEarlier) {
		t.Errorf("kept: %v %v", err, calls)
	}
	// a folder that changed is read again; one that is gone is forgotten
	putFile(t, r, "media/usb2/journal/"+second+"/system@a-6-6.journal", "cc")
	if err := os.RemoveAll(r.join("media/usb2/journal/" + tailEarlier)); err != nil {
		t.Fatal(err)
	}
	calls = nil
	boots, _ = j.Boots(context.Background())
	if len(calls) != 2 || len(boots) != 3 {
		t.Errorf("changed: %d calls, %+v", len(calls), boots)
	}
}

// Task 197: an earlier boot's start from its copies' headers, without journalctl.
func TestJournalStickBootStart(t *testing.T) {
	r := bootFolderRoot(t)
	header := func(boot string, rt, mono uint64) string {
		b := make([]byte, 272)
		copy(b, "LPKSHHRH")
		id, _ := hex.DecodeString(boot)
		copy(b[56:], id)
		binary.LittleEndian.PutUint64(b[88:], 272)
		binary.LittleEndian.PutUint64(b[192:], rt)
		binary.LittleEndian.PutUint64(b[200:], mono)
		return string(b)
	}
	dir := "media/usb2/journal/" + tailEarlier + "/"
	putFile(t, r, dir+"system@a-1-1.journal", header(tailEarlier, 1757000000000000, 60000000))
	putFile(t, r, dir+"system@a-2-2.journal", header(tailEarlier, 1757100000000000, 7200000000)) // the newest
	putFile(t, r, dir+"system@a-3-3.journal", header("33333333333333333333333333333333", 1757900000000000, 1))
	putFile(t, r, dir+"system@a-4-4.journal", "not a journal file")
	ran := false
	j := JournalLog{Root: r, Run: func(context.Context, string, ...string) ([]byte, error) { ran = true; return nil, errors.New("no") }}
	got, ok := j.BootStart(context.Background(), tailEarlier)
	if !ok || !got.Equal(time.UnixMicro(1757100000000000-7200000000)) || ran {
		t.Errorf("start %v %v, journalctl ran %v", got, ok, ran)
	}
	// a boot without a folder of its own: journalctl as before
	if _, ok := j.BootStart(context.Background(), "44444444444444444444444444444444"); ok || !ran {
		t.Errorf("no folder: ok %v ran %v", ok, ran)
	}
}

// Task 197: a read of this boot since a time after the last copy is all in RAM.
func TestJournalSinceLastCopy(t *testing.T) {
	r := bootFolderRoot(t)
	now := time.Unix(1789240000, 0)
	j := JournalLog{Root: r, Now: func() time.Time { return now }}
	// no copy in this boot yet: everything of it is in RAM
	if a := j.args(LogQuery{Boot: "0", Since: "-60s"}); slices.Contains(a, argThisBoot) || !slices.Contains(a, argRAMActive) {
		t.Errorf("before a copy: %v", a)
	}
	putFile(t, r, "run/occu-journal/sync.state", "LAST_SYNC="+strconv.FormatInt(now.Add(-30*time.Second).Unix(), 10)+"\n")
	for _, tc := range []struct {
		since string
		ram   bool
	}{
		{"-20s", true}, {"-60s", false}, {"-1min", false}, {"-2h", false},
		{"@" + strconv.FormatInt(now.Add(-10*time.Second).Unix(), 10), true},
		{"@" + strconv.FormatInt(now.Add(-time.Hour).Unix(), 10), false},
		{"2026-09-08 19:00", false}, {"", false}, {"@x", false},
	} {
		a := j.args(LogQuery{Boot: "0", Since: tc.since})
		if got := !slices.Contains(a, argThisBoot); got != tc.ram || !slices.Contains(a, argRAMActive) {
			t.Errorf("since %q: RAM only %v, want %v: %v", tc.since, got, tc.ram, a)
		}
	}
	// every boot, or an earlier one: as before
	if a := j.args(LogQuery{Since: "-20s"}); !slices.Contains(a, argEarlier) {
		t.Errorf("every boot: %v", a)
	}
}

// Task 197: ReadNew gives what is new after the first read, and the whole boot without copies.
func TestJournalReadNew(t *testing.T) {
	r := bootFolderRoot(t)
	var calls [][]string
	answer := `{"MESSAGE":"one","__REALTIME_TIMESTAMP":"1789236000000000"}` + "\n-- cursor: c1\n"
	j := JournalLog{Root: r, Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		return []byte(answer), nil
	}}
	var tail JournalTail
	q := LogQuery{Unit: "hmipserver", Contains: "x", Limit: 5}
	lines, fresh, err := j.ReadNew(&tail, q)
	if err != nil || !fresh || len(lines) != 1 || lines[0].Message != "one" {
		t.Fatalf("first: %v %v %+v", err, fresh, lines)
	}
	a := strings.Join(calls[0], " ")
	if !strings.HasPrefix(a, "-b -o json") || !strings.Contains(a, "-u hmipserver.service") || !strings.Contains(a, "-g x") || strings.Contains(a, "-n 5") {
		t.Errorf("first args: %s", a)
	}
	answer = `{"MESSAGE":"two","__REALTIME_TIMESTAMP":"1789236001000000"}` + "\n-- cursor: c2\n"
	lines, fresh, _ = j.ReadNew(&tail, q)
	if fresh || len(lines) != 1 || lines[0].Message != "two" || !slices.Contains(calls[1], "--after-cursor=c1") {
		t.Errorf("second: %v %+v %v", fresh, lines, calls[1])
	}
	// without copies: the whole boot, its newest q.Limit
	putFile(t, r, "proc/mounts", "/dev/sda1 /media/usb1 vfat rw 0 0\n")
	_, fresh, _ = j.ReadNew(&tail, q)
	if a := strings.Join(calls[2], " "); !fresh || !strings.Contains(a, "-n 5") || strings.Contains(a, "--file=") {
		t.Errorf("no copies: %v %s", fresh, a)
	}
}
