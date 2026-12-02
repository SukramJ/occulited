package updatehealth

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func before() Snapshot {
	return Snapshot{
		Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), Version: "2.1.0-rc.0", BootVersion: "2.1.0-rc.0", RootReadOnly: true,
		Addons:  []Addon{{ID: "hmm", Version: "3.10.1", Active: true}, {ID: "redmatic", Version: "10.0.0", Active: true}, {ID: "off", Version: "1.0", Active: false}},
		Configs: map[string]string{"/etc/config/ids": "aa", "/etc/config/rfd.conf": "bb", "/etc/config/keys": ""},
		Failed:  []string{"old-failure.service"},
	}
}

func after() Snapshot {
	s := before()
	s.Time = s.Time.Add(10 * time.Minute)
	s.Version, s.BootVersion = "2.1.0-rc.1", "2.1.0-rc.1"
	return s
}

func expectation() Expectation {
	return Expectation{Started: time.Date(2026, 12, 2, 12, 1, 0, 0, time.UTC), BootID: "boot-a", File: "openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip", Target: "2.1.0-rc.1", Before: before()}
}

// The comparison: an update that left everything as it was and installed what it was to install
// is ok; every difference is one problem with its subject.
func TestCompare(t *testing.T) {
	r := Compare(expectation(), after())
	if !r.OK || len(r.Problems) != 0 || r.From != "2.1.0-rc.0" || r.To != "2.1.0-rc.1" || r.Target != "2.1.0-rc.1" || r.File == "" || r.Problems == nil {
		t.Fatalf("a clean update: %+v", r)
	}
	if !r.Checked.Equal(after().Time) || !r.Started.Equal(expectation().Started) {
		t.Errorf("times: %+v", r)
	}
	for _, c := range []struct {
		name string
		edit func(e *Expectation, a *Snapshot)
		want []Problem
	}{
		{"the old version still runs (the recovery refused or failed)", func(_ *Expectation, a *Snapshot) { a.Version, a.BootVersion = "2.1.0-rc.0", "2.1.0-rc.0" },
			[]Problem{{Code: ProblemVersion, Expected: "2.1.0-rc.1", Found: "2.1.0-rc.0"}}},
		{"the boot partition was not written", func(_ *Expectation, a *Snapshot) { a.BootVersion = "2.1.0-rc.0" },
			[]Problem{{Code: ProblemBootVersion, Expected: "2.1.0-rc.1", Found: "2.1.0-rc.0"}}},
		{"an addon is gone", func(_ *Expectation, a *Snapshot) { a.Addons = a.Addons[1:] },
			[]Problem{{Code: ProblemAddonMissing, Subject: "hmm"}}},
		{"an addon does not run any more", func(_ *Expectation, a *Snapshot) {
			a.Addons = []Addon{{ID: "hmm", Active: true}, {ID: "redmatic"}, {ID: "off"}}
		},
			[]Problem{{Code: ProblemAddonInactive, Subject: "redmatic"}}},
		{"an addon that was off stays off, one that was off and runs now is fine, a new one too", func(_ *Expectation, a *Snapshot) {
			a.Addons = []Addon{{ID: "hmm", Active: true}, {ID: "redmatic", Active: true}, {ID: "off", Active: true}, {ID: "new", Active: false}}
		}, nil},
		{"a configuration file changed", func(_ *Expectation, a *Snapshot) {
			a.Configs = map[string]string{"/etc/config/ids": "aa", "/etc/config/rfd.conf": "cc"}
		},
			[]Problem{{Code: ProblemConfigChanged, Subject: "/etc/config/rfd.conf"}}},
		{"a configuration file is gone", func(_ *Expectation, a *Snapshot) {
			a.Configs = map[string]string{"/etc/config/ids": "", "/etc/config/rfd.conf": "bb"}
		},
			[]Problem{{Code: ProblemConfigMissing, Subject: "/etc/config/ids"}}},
		{"a file an older occulited kept and this one does not watch any more (task 532 narrowed the list)", func(e *Expectation, a *Snapshot) {
			e.Before.Configs["/usr/local/etc/occulite/occulited.json"] = "ee"
		}, nil},
		{"a file that was not there before may appear", func(_ *Expectation, a *Snapshot) { a.Configs["/etc/config/keys"] = "dd" }, nil},
		{"a unit failed that had not", func(_ *Expectation, a *Snapshot) {
			a.Failed = []string{"rfd.service", "old-failure.service", "addon-hmm.service"}
		},
			[]Problem{{Code: ProblemUnitFailed, Subject: "addon-hmm.service"}, {Code: ProblemUnitFailed, Subject: "rfd.service"}}},
		{"a unit that had failed before is no news, one that recovered neither", func(_ *Expectation, a *Snapshot) { a.Failed = nil }, nil},
		{"the root filesystem is writable", func(_ *Expectation, a *Snapshot) { a.RootReadOnly = false },
			[]Problem{{Code: ProblemRootWritable}}},
		{"a root filesystem that was writable before stays unremarked", func(e *Expectation, a *Snapshot) { e.Before.RootReadOnly, a.RootReadOnly = false, false }, nil},
		{"no target known: the version is not judged", func(e *Expectation, a *Snapshot) { e.Target = ""; a.Version, a.BootVersion = "3.89.14", "3.89.14" }, nil},
		{"a system without a boot partition's version", func(_ *Expectation, a *Snapshot) { a.BootVersion = "" }, nil},
		{"several at once, in a fixed order", func(_ *Expectation, a *Snapshot) {
			a.Version = "2.1.0-rc.0"
			a.Addons = nil
			a.Configs = map[string]string{"/etc/config/ids": "", "/etc/config/rfd.conf": "", "/etc/config/keys": ""}
			a.Failed = []string{"b.service", "a.service"}
			a.RootReadOnly = false
		}, []Problem{
			{Code: ProblemVersion, Expected: "2.1.0-rc.1", Found: "2.1.0-rc.0"},
			{Code: ProblemBootVersion, Expected: "2.1.0-rc.0", Found: "2.1.0-rc.1"},
			{Code: ProblemAddonMissing, Subject: "hmm"}, {Code: ProblemAddonMissing, Subject: "redmatic"}, {Code: ProblemAddonMissing, Subject: "off"},
			{Code: ProblemConfigMissing, Subject: "/etc/config/ids"}, {Code: ProblemConfigMissing, Subject: "/etc/config/rfd.conf"},
			{Code: ProblemUnitFailed, Subject: "a.service"}, {Code: ProblemUnitFailed, Subject: "b.service"},
			{Code: ProblemRootWritable},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, a := expectation(), after()
			c.edit(&e, &a)
			r := Compare(e, a)
			if c.want == nil {
				c.want = []Problem{}
			}
			if !reflect.DeepEqual(r.Problems, c.want) || r.OK != (len(c.want) == 0) {
				t.Errorf("problems %+v (ok %v)\nwant     %+v", r.Problems, r.OK, c.want)
			}
		})
	}
}

// The store: what the install writes down waits for another boot; the check files its result at
// the head of the history, which keeps the newest; an acknowledgement is for the newest.
func TestStore(t *testing.T) {
	s := &Store{Dir: t.TempDir(), Keep: 3}
	if _, err := s.Pending(); err != ErrNoExpectation {
		t.Fatalf("pending in an empty directory: %v", err)
	}
	if h := s.History(); h == nil || len(h) != 0 || s.Latest() != nil {
		t.Fatalf("history of an empty directory: %v", h)
	}
	if done, err := s.Ack(); done || err != nil {
		t.Errorf("ack without a result: %v %v", done, err)
	}
	if _, ok, err := s.Finish("boot-b", after()); ok || err != ErrNoExpectation {
		t.Errorf("finish without an expectation: %v %v", ok, err)
	}

	if err := s.Expect(expectation()); err != nil {
		t.Fatal(err)
	}
	if e, err := s.Pending(); err != nil || e.Target != "2.1.0-rc.1" || e.Before.Version != "2.1.0-rc.0" || len(e.Before.Addons) != 3 {
		t.Fatalf("pending: %+v %v", e, err)
	}
	// the boot the install was started in: nothing to check yet, the expectation stays
	if _, ok, err := s.Finish("boot-a", after()); ok || err != nil {
		t.Fatalf("finished in the install's own boot: %v %v", ok, err)
	}
	if _, err := s.Pending(); err != nil {
		t.Fatal("the expectation went with the early finish")
	}
	// the next boot: checked, filed, the expectation gone
	r, ok, err := s.Finish("boot-b", after())
	if !ok || err != nil || !r.OK {
		t.Fatalf("finish: %+v %v %v", r, ok, err)
	}
	if _, err := s.Pending(); err != ErrNoExpectation {
		t.Error("the expectation stayed after its check")
	}
	if l := s.Latest(); l == nil || !l.OK || l.Acknowledged || l.To != "2.1.0-rc.1" {
		t.Fatalf("latest: %+v", l)
	}
	if done, err := s.Ack(); !done || err != nil {
		t.Fatalf("ack: %v %v", done, err)
	}
	if done, _ := s.Ack(); done {
		t.Error("acknowledged twice")
	}
	if !s.Latest().Acknowledged {
		t.Error("the acknowledgement is not kept")
	}

	// more updates than the history keeps: the newest first, the oldest gone
	for i, v := range []string{"2.1.0", "2.1.1", "2.1.2"} {
		e := expectation()
		e.Target, e.Started = v, e.Started.Add(time.Duration(i+1)*time.Hour)
		if err := s.Expect(e); err != nil {
			t.Fatal(err)
		}
		a := after()
		a.Version, a.BootVersion = v, v
		if i == 2 {
			a.Failed = append(a.Failed, "rfd.service")
		}
		if _, ok, err := s.Finish("boot-"+v, a); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	h := s.History()
	if len(h) != 3 || h[0].Target != "2.1.2" || h[1].Target != "2.1.1" || h[2].Target != "2.1.0" {
		t.Fatalf("history: %+v", h)
	}
	if h[0].OK || h[0].Acknowledged || len(h[0].Problems) != 1 {
		t.Errorf("the newest: %+v", h[0])
	}

	// an expectation without a boot id (the kernel did not tell) is checked at the next start
	e := expectation()
	e.BootID = ""
	_ = s.Expect(e)
	if _, ok, err := s.Finish("", after()); !ok || err != nil {
		t.Errorf("no boot id: %v %v", ok, err)
	}
	// Forget: the reboot did not start
	_ = s.Expect(expectation())
	s.Forget()
	if _, err := s.Pending(); err != ErrNoExpectation {
		t.Error("forgotten, still pending")
	}
}

// What cannot be read is not an expectation and not a history: the check then has nothing to
// hold the system against, and says nothing rather than something wrong.
func TestStoreUnreadableFiles(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Dir: dir}
	for _, body := range []string{"", "not json", "{}", `{"started":"0001-01-01T00:00:00Z"}`, "[1,2,3]"} {
		if err := os.WriteFile(filepath.Join(dir, expectFile), []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pending(); err != ErrNoExpectation {
			t.Errorf("%q: %v", body, err)
		}
		if _, err := os.Stat(filepath.Join(dir, expectFile)); !os.IsNotExist(err) {
			t.Errorf("%q: the unreadable expectation stayed", body)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, historyFile), []byte("not json"), 0o640)
	if h := s.History(); len(h) != 0 {
		t.Errorf("history from garbage: %v", h)
	}
	// a history that cannot be read is replaced by the next result, not appended to
	_ = s.Expect(expectation())
	if _, ok, err := s.Finish("boot-b", after()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if h := s.History(); len(h) != 1 || s.keep() != historyKeep {
		t.Errorf("history: %v", h)
	}
	// a directory that cannot be written: the error is the caller's to log
	ro := &Store{Dir: filepath.Join(dir, "missing")}
	if err := ro.Expect(expectation()); err == nil {
		t.Error("an expectation written into a directory that is not there")
	}
	if done, err := ro.Ack(); done || err != nil {
		t.Errorf("ack in a missing directory: %v %v", done, err)
	}
}

// A result that cannot be filed keeps its expectation: the check runs again at the next start.
func TestFinishKeepsTheExpectationWhenTheHistoryCannotBeWritten(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Dir: dir}
	_ = s.Expect(expectation())
	// the history's place is taken by a directory: the rename over it fails
	if err := os.Mkdir(filepath.Join(dir, historyFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, historyFile, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r, ok, err := s.Finish("boot-b", after())
	if !ok || err == nil || !r.OK {
		t.Fatalf("finish: %+v %v %v", r, ok, err)
	}
	if _, err := s.Pending(); err != nil {
		t.Error("the expectation is gone although its result was not filed")
	}
}
