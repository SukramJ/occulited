// Package updatehealth checks a system update at the first start after it (openccu-lite task
// 532): what the build lanes checked by hand after every lab update - the version that runs, both
// partitions written, the addons back, the configuration untouched, no unit failed, the root
// filesystem read-only - and users saw nothing of.
//
// Before the reboot into the recovery the install records what it expects: the version it
// installs and a snapshot of the system as it runs (Expect). At the first start after it, once
// the boot has settled, a second snapshot is held against that (Finish): the result says "the
// update to X succeeded" or what differs, goes into the journal and into the update history
// (History), and the Updates page and a Status warning show it until it is acknowledged (Ack).
//
// The package is the comparison and its two files in occulited's state directory; taking a
// snapshot is the caller's (it needs the service manager and the addon list).
package updatehealth

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/hobbyquaker/occulited/internal/atomicfile"
)

// Snapshot is the system at one moment, as far as an update must keep it.
type Snapshot struct {
	Time time.Time `json:"time"`
	// Version is the release that runs (openccu-lite's version, or OpenCCU's), BootVersion the
	// one the boot partition carries (its VERSION file's release): after an update that wrote
	// both partitions they are the same.
	Version     string `json:"version"`
	BootVersion string `json:"boot_version,omitempty"`
	// Addons are the installed addons: whether each is switched on and running.
	Addons []Addon `json:"addons"`
	// Configs are the files no update may change: path -> sha256, "" for a file that is not there.
	Configs map[string]string `json:"configs"`
	// Failed are the units systemd calls failed.
	Failed []string `json:"failed"`
	// RootReadOnly: / is mounted read-only (what an image's root filesystem is).
	RootReadOnly bool `json:"root_read_only"`
}

// Addon is one installed addon in a snapshot.
type Addon struct {
	ID      string `json:"id"`
	Version string `json:"version,omitempty"`
	// Active: its unit is running (or ran to completion without an error).
	Active bool `json:"active"`
}

// Expectation is what the install wrote down before the reboot.
type Expectation struct {
	// Started is when the install was started, BootID the boot it was started in: the check
	// runs in another one.
	Started time.Time `json:"started"`
	BootID  string    `json:"boot_id"`
	// File is the staged file, Target the version it installs ("" when neither the image nor the
	// file's name told).
	File   string `json:"file"`
	Target string `json:"target,omitempty"`
	// Before is the system as it ran.
	Before Snapshot `json:"before"`
}

// Problem is one thing that is not as it was, or not as the update should have left it.
type Problem struct {
	// Code: version, boot-version, addon-missing, addon-inactive, config-changed,
	// config-missing, unit-failed, root-writable.
	Code string `json:"code"`
	// Subject is the addon, the file or the unit; empty for the system's own.
	Subject string `json:"subject,omitempty"`
	// Expected and Found, where the problem is a difference of two values.
	Expected string `json:"expected,omitempty"`
	Found    string `json:"found,omitempty"`
}

// The codes of a Problem.
const (
	ProblemVersion       = "version"
	ProblemBootVersion   = "boot-version"
	ProblemAddonMissing  = "addon-missing"
	ProblemAddonInactive = "addon-inactive"
	ProblemConfigChanged = "config-changed"
	ProblemConfigMissing = "config-missing"
	ProblemUnitFailed    = "unit-failed"
	ProblemRootWritable  = "root-writable"
)

// Result is one update's outcome, an entry of the history.
type Result struct {
	// Started is when the install was started, Checked when the system was looked at after it.
	Started time.Time `json:"started"`
	Checked time.Time `json:"checked"`
	File    string    `json:"file"`
	// From is the version that ran before, Target the one the update was to install, To the one
	// that runs now.
	From   string `json:"from"`
	Target string `json:"target,omitempty"`
	To     string `json:"to"`
	// OK: nothing differs. Problems is what does.
	OK       bool      `json:"ok"`
	Problems []Problem `json:"problems"`
	// Acknowledged: the user has seen it; the page's notice and the Status warning are gone.
	Acknowledged bool `json:"acknowledged"`
}

// Compare holds the system after the update against what was written down before it.
func Compare(e Expectation, after Snapshot) Result {
	r := Result{Started: e.Started, Checked: after.Time, File: e.File, From: e.Before.Version, Target: e.Target, To: after.Version, Problems: []Problem{}}
	add := func(p Problem) { r.Problems = append(r.Problems, p) }
	// the version: the one the update was to install - or, when that is not known, at least not
	// nothing
	if e.Target != "" && after.Version != e.Target {
		add(Problem{Code: ProblemVersion, Expected: e.Target, Found: after.Version})
	}
	// both partitions written: the boot partition carries the version that runs
	if after.BootVersion != "" && after.BootVersion != after.Version {
		add(Problem{Code: ProblemBootVersion, Expected: after.Version, Found: after.BootVersion})
	}
	// the addons that were there are there, and those that ran run
	now := map[string]Addon{}
	for _, a := range after.Addons {
		now[a.ID] = a
	}
	for _, a := range e.Before.Addons {
		got, ok := now[a.ID]
		switch {
		case !ok:
			add(Problem{Code: ProblemAddonMissing, Subject: a.ID})
		case a.Active && !got.Active:
			add(Problem{Code: ProblemAddonInactive, Subject: a.ID})
		}
	}
	// the configuration: every file as it was
	paths := make([]string, 0, len(e.Before.Configs))
	for p := range e.Before.Configs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		before := e.Before.Configs[p]
		got, watched := after.Configs[p]
		switch {
		case !watched:
			// the running occulited no longer counts it among the kept files (an expectation
			// written by an older one, whose list was longer): a release may change it
		case before == "":
			// it was not there before: nothing to keep
		case got == "":
			add(Problem{Code: ProblemConfigMissing, Subject: p})
		case got != before:
			add(Problem{Code: ProblemConfigChanged, Subject: p})
		}
	}
	// units that failed and had not before
	was := map[string]bool{}
	for _, u := range e.Before.Failed {
		was[u] = true
	}
	failed := append([]string(nil), after.Failed...)
	sort.Strings(failed)
	for _, u := range failed {
		if !was[u] {
			add(Problem{Code: ProblemUnitFailed, Subject: u})
		}
	}
	// the root filesystem read-only, where it was before
	if e.Before.RootReadOnly && !after.RootReadOnly {
		add(Problem{Code: ProblemRootWritable})
	}
	r.OK = len(r.Problems) == 0
	return r
}

// Store keeps the pending expectation and the history in a directory.
type Store struct {
	// Dir is occulited's state directory.
	Dir string
	// Keep is how many results the history holds (historyKeep when 0).
	Keep int

	mu sync.Mutex
}

const (
	expectFile  = "update-expect.json"
	historyFile = "update-history.json"
	historyKeep = 20
)

// ErrNoExpectation: no update is waiting for its check.
var ErrNoExpectation = errors.New("no update is waiting for its check")

func (s *Store) path(name string) string { return filepath.Join(s.Dir, name) }

func writeAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(b, '\n'), 0o640)
}

// Expect writes down what an install expects; it replaces one that was never checked.
func (s *Store) Expect(e Expectation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeAtomic(s.path(expectFile), e)
}

// Forget removes the expectation: the reboot did not start.
func (s *Store) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.Remove(s.path(expectFile))
}

// Pending is the expectation that waits for its check, ErrNoExpectation when there is none. One
// that cannot be read is removed: nothing can be held against it.
func (s *Store) Pending() (*Expectation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.path(expectFile))
	if err != nil {
		return nil, ErrNoExpectation
	}
	var e Expectation
	if err := json.Unmarshal(b, &e); err != nil || e.Started.IsZero() {
		_ = os.Remove(s.path(expectFile))
		return nil, ErrNoExpectation
	}
	return &e, nil
}

// Finish compares the pending expectation with the system as it is now, puts the result at the
// head of the history and removes the expectation. bootID is the running boot's: in the boot the
// install was started in there is nothing to check yet (ok false, no error).
func (s *Store) Finish(bootID string, after Snapshot) (r Result, ok bool, err error) {
	e, err := s.Pending()
	if err != nil {
		return Result{}, false, err
	}
	if e.BootID != "" && e.BootID == bootID {
		return Result{}, false, nil
	}
	r = Compare(*e, after)
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.readHistory()
	h = append([]Result{r}, h...)
	if keep := s.keep(); len(h) > keep {
		h = h[:keep]
	}
	if err := writeAtomic(s.path(historyFile), h); err != nil {
		return r, true, err
	}
	_ = os.Remove(s.path(expectFile))
	return r, true, nil
}

func (s *Store) keep() int {
	if s.Keep > 0 {
		return s.Keep
	}
	return historyKeep
}

func (s *Store) readHistory() []Result {
	b, err := os.ReadFile(s.path(historyFile))
	if err != nil {
		return nil
	}
	var h []Result
	if json.Unmarshal(b, &h) != nil {
		return nil
	}
	return h
}

// History is the updates' results, the newest first.
func (s *Store) History() []Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.readHistory()
	if h == nil {
		h = []Result{}
	}
	return h
}

// Latest is the newest result, nil before the first.
func (s *Store) Latest() *Result {
	if h := s.History(); len(h) > 0 {
		return &h[0]
	}
	return nil
}

// Ack marks the newest result as seen; false when there is none or it was seen already.
func (s *Store) Ack() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.readHistory()
	if len(h) == 0 || h[0].Acknowledged {
		return false, nil
	}
	h[0].Acknowledged = true
	return true, writeAtomic(s.path(historyFile), h)
}
