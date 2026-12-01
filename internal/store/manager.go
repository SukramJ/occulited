package store

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The storage modes, the journal's vocabulary (task 194, internal/system/journalconf.go):
//
//	ram         memory in front of the file, written at a clean stop only (task 161, the
//	            maintainer 2026-11-24: "only at shutdown"; before, ram kept no file at all) - the
//	            file is read at the start, a power loss loses what came since it
//	ram-sync    memory in front of the file; what is new is appended to the delta log at the
//	            interval and at a clean stop, and the file is written whole once a week (task 196,
//	            delta.go) - a power loss loses what came since the last append
//	persistent  every round goes into the file as it is taken (one transaction per sample round);
//	            what a keeper marks deferrable - the state store's timestamp-only refreshes, 97 %
//	            of the events (task 194's measurement) - waits for the interval as in ram-sync
//
// A USB stick takes a snapshot of ram-sync's file, never the file itself (task 229, mirror.go).
const (
	ModeRAM        = "ram"
	ModeRAMSync    = "ram-sync"
	ModePersistent = "persistent"
)

// The write interval: 5min to 1d (task 161 added 5min); when none is set 1h, and 6h on the
// products whose default is ram-sync - the SD-card ones (task 196, the maintainer 2026-11-29:
// "default auf 6h mit sd karte").
const (
	DefaultInterval   = "1h"
	DefaultIntervalSD = "6h"
	minInterval       = 5 * time.Minute
	maxInterval       = 24 * time.Hour
)

// DefaultIntervalFor is the product's default write interval.
func DefaultIntervalFor(platform string) string {
	if DefaultMode(platform) == ModeRAMSync {
		return DefaultIntervalSD
	}
	return DefaultInterval
}

// parseInterval is ParseInterval with the product's default for an empty one.
func (m *Manager) parseInterval(s string) (time.Duration, error) {
	if strings.TrimSpace(s) == "" {
		s = DefaultIntervalFor(m.Platform)
	}
	return ParseInterval(s)
}

// Intervals are the choices the UI offers between "immediately" (persistent) and "only at
// shutdown" (ram), task 161.
var Intervals = []string{"5min", "15min", "1h", "6h", "24h"}

// DefaultMode is the product's default, as the journal's (lite-journal-persist): the products that
// live on a host's disk write straight to it, the SD-card products keep the data in memory and
// write it at the interval.
func DefaultMode(platform string) string {
	switch platform {
	case "ova", "oci", "lxc":
		return ModePersistent
	}
	return ModeRAMSync
}

// ValidMode says whether m is a mode or empty (the product's default).
func ValidMode(m string) bool {
	switch m {
	case "", ModeRAM, ModeRAMSync, ModePersistent:
		return true
	}
	return false
}

var intervalRe = regexp.MustCompile(`^([0-9]+)(min|h|d)$`)

// ParseInterval reads an interval as the journal writes one (30min, 6h, 1d); empty is the default.
func ParseInterval(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		s = DefaultInterval
	}
	m := intervalRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("the write interval is minutes, hours or days, e.g. 15min, 1h or 1d")
	}
	n, _ := strconv.Atoi(m[1])
	d := time.Duration(n) * map[string]time.Duration{"min": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	if d < minInterval || d > maxInterval {
		return 0, fmt.Errorf("the write interval is 5min to 1d")
	}
	return d, nil
}

// A Keeper is one owner of data in the file: the health history now, the state store and the
// datapoint history later. The Manager opens and closes the file and decides when to write; the
// keeper holds the data in memory and says what is new.
type Keeper interface {
	// Bucket is the keeper's top-level bucket.
	Bucket() string
	// Restore hands over what the file holds for the bucket right after it was opened, each series
	// oldest first. Memory may already hold rows (a switch out of ram): the keeper merges.
	Restore(series map[string][]Row)
	// Pending returns the rows not written yet - all of them, as Replace series, when all is set
	// (after an open) - and a function the Manager calls once they are committed.
	Pending(all bool) ([]Series, func())
}

// An EntryKeeper keeps keyed entries instead of rings (the state store, task 194): one bucket
// per group (the interface) under its top-level bucket, one key per entry.
type EntryKeeper interface {
	Bucket() string
	// RestoreEntries hands over what the file holds right after it was opened, by group and key.
	RestoreEntries(groups map[string]map[string][]byte)
	// PendingEntries returns the entries the file lacks - every one after an open (all) - and the
	// function the Manager calls once they are committed. urgent is a persistent commit between
	// two intervals: the keeper returns only what must not wait (a value that changed), and
	// keeps the rest for the next interval.
	PendingEntries(all, urgent bool) ([]Entry, func())
}

// A Counter says how many things a keeper holds, for the status (datapoints, series).
type Counter interface {
	Count() int
}

// DefaultKickDelay gathers the kicks of one burst - a device's multicall of a dozen events - into
// one commit in persistent mode.
const DefaultKickDelay = 2 * time.Second

// Manager owns the file for its keepers: which mode is in force, when the file is open, when
// the pending rows are committed.
type Manager struct {
	Path     string
	Platform string
	Rows     int // the ring's length, DefaultRows when 0
	Log      *slog.Logger
	// KickDelay is how long a persistent commit waits after a kick for more of the same burst;
	// DefaultKickDelay when 0.
	KickDelay time.Duration

	mu       sync.Mutex
	keepers  []Keeper
	entries  []EntryKeeper
	mode     string // as configured, "" = the product's default
	interval time.Duration
	db       *DB
	// full: the next write is a whole one (Replace), the file having just been opened
	full     bool
	openErr  string
	lastSync time.Time
	lastErr  string
	nextSync time.Time
	kickAt   time.Time // persistent: the commit a kick asked for, after KickDelay
	kick     chan struct{}
	changed  chan struct{}
	done     chan struct{}
	// ms is the snapshot on a USB stick (task 229, mirror.go)
	ms mirrorState
	// task 196: the open file's generation, the delta's valid length, the last full write, and
	// whether the last write was a full one (the stick's copy follows only those)
	gen       uint64
	deltaSize int64
	lastFull  time.Time
	wroteFull bool
	// FullEvery is how often ram-sync writes the file whole (DefaultFullEvery when 0)
	FullEvery time.Duration
}

// DefaultFullEvery: ram-sync writes the file whole once a week (or earlier, when the delta passes
// DeltaMax); in between only the delta grows. With a copy on a USB stick, which takes the whole
// file, once a day (MirrorFullEvery).
const (
	DefaultFullEvery = 7 * 24 * time.Hour
	MirrorFullEvery  = 24 * time.Hour
)

func (m *Manager) fullEvery() time.Duration {
	switch {
	case m.FullEvery > 0:
		return m.FullEvery
	case m.ms.mirror != nil:
		return MirrorFullEvery
	}
	return DefaultFullEvery
}

// Register adds a keeper; before Start.
func (m *Manager) Register(k Keeper) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keepers = append(m.keepers, k)
}

// RegisterEntries adds a keeper of keyed entries; before Start.
func (m *Manager) RegisterEntries(k EntryKeeper) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, k)
}

func (m *Manager) rows() int {
	if m.Rows > 0 {
		return m.Rows
	}
	return DefaultRows
}

func (m *Manager) kickDelay() time.Duration {
	if m.KickDelay > 0 {
		return m.KickDelay
	}
	return DefaultKickDelay
}

func (m *Manager) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

// Effective is the mode in force: the configured one, or the product's default.
func (m *Manager) effective() string {
	if m.mode != "" {
		return m.mode
	}
	return DefaultMode(m.Platform)
}

// Start takes the configured mode and interval and, unless the mode is ram, opens the file and
// hands its content to the keepers. A file that cannot be opened leaves the data in memory, with
// a warning: occulited starts all the same.
func (m *Manager) Start(mode, interval string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kick == nil {
		m.kick, m.changed, m.done = make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	}
	if !ValidMode(mode) {
		m.log().Warn("store: the mode in occulited.json is not one of ram, ram-sync, persistent - the product's default applies", "mode", mode)
		mode = ""
	}
	d, err := m.parseInterval(interval)
	if err != nil {
		m.log().Warn("store: the write interval in occulited.json is not valid - the product's default applies", "interval", interval, "default", DefaultIntervalFor(m.Platform), "err", err)
		d, _ = m.parseInterval("")
	}
	m.mode, m.interval = mode, d
	m.applyLocked(true)
}

// buffered says whether the mode keeps the data in memory and appends to the delta log (task 196):
// ram-sync at the interval and at a clean stop, ram at a clean stop only (task 161).
func buffered(mode string) bool { return mode == ModeRAMSync || mode == ModeRAM }

// applyLocked opens the file for the mode in force (every mode has one since task 161) and sets
// the next interval write; ram has none. start is the open at occulited's start, when memory
// holds nothing the file has not seen (task 208).
func (m *Manager) applyLocked(start bool) {
	eff := m.effective()
	if m.db == nil {
		// task 229: a newer snapshot on the USB stick replaces the local file before it is opened
		loaded := m.ms.loaded
		m.importLocked()
		imported := !m.ms.loaded.Equal(loaded)
		db, err := Open(m.Path)
		switch {
		case db == nil:
			m.openErr = err.Error()
			m.log().Warn("store: the database could not be opened - the data stays in memory", "path", m.Path, "err", err)
			return
		case err != nil:
			m.log().Warn("store: the database was unreadable - moved aside, starting empty", "path", m.Path, "err", err)
		}
		m.db, m.openErr = db, ""
		m.gen, _ = db.Gen()
		// task 196: the delta's records of this generation, replayed in memory onto the file's
		// content; a torn tail is dropped, the records before it stay
		d, derr := readDelta(DeltaPath(m.Path), m.gen)
		switch {
		case derr != nil:
			m.log().Warn("store: the delta log could not be read - the file's content alone is restored", "path", DeltaPath(m.Path), "err", derr)
		case d.stale:
			m.log().Info("store: a delta log of an earlier file generation was left aside", "path", DeltaPath(m.Path), "size", d.size)
		case d.valid < d.size:
			m.log().Warn("store: the delta log ends in a torn or damaged record - the records before it are kept", "path", DeltaPath(m.Path), "records", d.records, "dropped_bytes", d.size-d.valid)
		}
		m.deltaSize = 0
		if !d.stale {
			m.deltaSize = d.valid
		}
		for _, k := range m.keepers {
			series, err := db.ReadRings(k.Bucket())
			if err != nil {
				m.log().Warn("store: the database could not be read", "bucket", k.Bucket(), "err", err)
				continue
			}
			replayRings(series, k.Bucket(), d.series, m.rows())
			k.Restore(series)
		}
		for _, k := range m.entries {
			groups, err := db.ReadEntries(k.Bucket())
			if err != nil {
				m.log().Warn("store: the database could not be read", "bucket", k.Bucket(), "err", err)
				continue
			}
			replayEntries(groups, k.Bucket(), d.entries)
			k.RestoreEntries(groups)
		}
		// task 208: memory is now exactly the file and its delta, so in ram-sync and ram the first
		// write after a start appends to the delta like any later one, instead of writing the file
		// whole (3.5 MB on a production-sized store, at every start - in ram at every stop). The
		// whole write stays where memory and file may differ or the file is not the delta's: a
		// file of no full write (older than task 196, or new), one moved aside as unreadable, a
		// delta that could not be read or is of another generation, a snapshot loaded from the
		// USB stick, a switch of the file or out of ram at runtime (start false), persistent mode
		// (it commits in place). The weekly full write counts from the file's last one.
		m.lastFull = time.Time{}
		full, fullOK := db.FullAt()
		m.full = !(start && fullOK && err == nil && derr == nil && !d.stale && !imported && buffered(eff))
		if !m.full {
			m.lastFull = full
		}
		m.log().Info("store: database open", "path", m.Path, "mode", eff, "size", db.Size(), "delta_records", d.records, "full_write", m.full)
	}
	// ram-sync commits everything at the interval; persistent commits what was deferred; ram
	// writes at a clean stop only
	m.nextSync = time.Now().Add(m.interval)
	if eff == ModeRAM {
		m.nextSync = time.Time{}
	}
}

// ValidateFor is Validate on a product: a USB stick takes the snapshot of ram-sync only (task 229) -
// the mode chosen, or the product's default, must be ram-sync.
func ValidateFor(platform, mode, interval, location string) error {
	if err := Validate(mode, interval, location); err != nil {
		return err
	}
	eff := mode
	if eff == "" {
		eff = DefaultMode(platform)
	}
	if IsUSB(location) && eff != ModeRAMSync {
		return fmt.Errorf("a USB stick takes a copy of the database, made by ram-sync: choose RAM, written to the userfs (ram-sync) - the database itself never lives on a stick")
	}
	return nil
}

// Validate checks a mode, an interval and a location as the API takes them.
func Validate(mode, interval, location string) error {
	if !ValidMode(mode) {
		return fmt.Errorf("the storage is ram, ram-sync or persistent, or empty for the product's default")
	}
	if _, err := ParseInterval(interval); err != nil {
		return err
	}
	return ValidateLocation(location)
}

// Set changes the mode, the interval and the file at runtime (the API's PUT): a switch into ram
// writes what memory holds, and from then on the file is written at a clean stop only (task 161).
// Another path: the old file is written and closed, the new one opened, merged and written whole.
// path empty keeps the current one.
func (m *Manager) Set(mode, interval, path string) error {
	if err := Validate(mode, interval, ""); err != nil {
		return err
	}
	d, _ := m.parseInterval(interval)
	m.mu.Lock()
	// task 196: the delta belongs to ram-sync - leaving it with an open file writes the file whole
	// first, so no later open replays older records onto what persistent commits from here on
	next := mode
	if next == "" {
		next = DefaultMode(m.Platform)
	}
	if m.db != nil && m.deltaSize > 0 && buffered(m.effective()) && next == ModePersistent {
		_ = m.fullWriteLocked()
	}
	if m.db != nil && next == ModeRAM && m.effective() != ModeRAM {
		_ = m.writeLocked(false) // what came since the last write, before only the stop writes
	}
	if path != "" && path != m.Path {
		if m.db != nil {
			m.writeLocked(false)
			if err := m.db.Close(); err != nil {
				m.log().Warn("store: closing the database", "err", err)
			}
			m.db = nil
		}
		m.Path = path
	}
	m.mode, m.interval = mode, d
	m.applyLocked(false)
	if m.db != nil && m.full {
		m.writeLocked(false) // memory and file agree from here on
	}
	if m.db != nil && m.effective() == ModeRAMSync && m.ms.mirror != nil {
		// the stick takes a copy of the whole file: written whole first (task 196)
		if m.wroteFull || m.fullWriteLocked() == nil {
			m.copyLocked()
		}
	}
	m.mu.Unlock()
	select {
	case m.changed <- struct{}{}:
	default:
	}
	return nil
}

// Kick is the keepers' "a round was taken" or "a value changed": in persistent mode it is written
// after KickDelay (in the Run loop, not under the keeper's lock), what is deferrable excepted.
func (m *Manager) Kick() {
	if m.kick == nil {
		return
	}
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Flush writes what is pending now, whatever the mode (a clean stop, a test).
func (m *Manager) Flush() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writeLocked(false)
}

// writeLocked commits the keepers' pending rows and entries in one transaction; urgent is a
// persistent commit between two intervals, which leaves the deferrable entries for the interval, or
// ram-sync's interval append, which leaves them for the full write and the stop (task 196: the state
// store's timestamp-only refreshes, the bulk of a record's bytes; a power loss can leave an unchanged
// value's ts as old as the last full write, its value and lc stay exact).
// ram-sync appends them to the delta log instead (task 196); the first write after an open that
// needs it (task 208, applyLocked), and in ram-sync the first after FullEvery or once the delta passed
// DeltaMax, writes the file whole.
func (m *Manager) writeLocked(urgent bool) error {
	m.wroteFull = false
	if m.db == nil {
		return nil
	}
	ramSync := buffered(m.effective())
	if m.full || ramSync && (m.fullDue() || m.deltaSize >= DeltaMax) {
		return m.fullWriteLocked()
	}
	var all []Series
	var ents []Entry
	var marks []func()
	for _, k := range m.keepers {
		s, done := k.Pending(m.full)
		all = append(all, s...)
		if done != nil {
			marks = append(marks, done)
		}
	}
	for _, k := range m.entries {
		e, done := k.PendingEntries(m.full, urgent && !m.full)
		ents = append(ents, e...)
		if done != nil {
			marks = append(marks, done)
		}
	}
	now := time.Now()
	if ramSync && (len(all) > 0 || len(ents) > 0) {
		size, err := appendDelta(DeltaPath(m.Path), m.gen, m.deltaSize, all, ents)
		if err != nil {
			m.lastErr = err.Error()
			m.log().Warn("store: appending to the delta log failed - the rows stay in memory and are tried again", "err", err)
			return err
		}
		m.deltaSize = size
	} else if len(all) > 0 || len(ents) > 0 {
		if err := m.db.Write(all, ents, m.Rows); err != nil {
			m.lastErr = err.Error()
			m.log().Warn("store: writing the database failed - the rows stay in memory and are tried again", "err", err)
			return err
		}
	}
	for _, f := range marks {
		f()
	}
	m.full, m.lastSync, m.lastErr = false, now, ""
	return nil
}

// fullWriteLocked writes everything the keepers hold into a new file - packed, a new generation -
// renames it over the old one and removes the delta log (task 196). A failure leaves the old file
// and the delta as they were and the rows in memory.
func (m *Manager) fullWriteLocked() error {
	m.wroteFull = false
	if m.db == nil {
		return nil
	}
	var all []Series
	var ents []Entry
	var marks []func()
	for _, k := range m.keepers {
		s, done := k.Pending(true)
		all = append(all, s...)
		if done != nil {
			marks = append(marks, done)
		}
	}
	for _, k := range m.entries {
		e, done := k.PendingEntries(true, false)
		ents = append(ents, e...)
		if done != nil {
			marks = append(marks, done)
		}
	}
	gen := newGen(m.gen)
	tmp := m.Path + ".new"
	fail := func(err error) error {
		m.lastErr = err.Error()
		m.log().Warn("store: writing the database whole failed - the old file and the delta stay, the rows stay in memory", "err", err)
		return err
	}
	if err := WriteFresh(tmp, gen, time.Now(), all, ents); err != nil {
		return fail(err)
	}
	if err := m.db.Close(); err != nil {
		m.log().Warn("store: closing the database", "err", err)
	}
	m.db = nil
	if err := os.Rename(tmp, m.Path); err != nil {
		os.Remove(tmp)
		if db, oerr := Open(m.Path); db != nil {
			m.db = db
		} else {
			m.openErr = oerr.Error()
		}
		return fail(err)
	}
	syncDir(filepath.Dir(m.Path))
	m.gen = gen
	// the delta belongs to the old generation now; a power loss before this removal leaves a
	// delta no open replays
	if err := os.Remove(DeltaPath(m.Path)); err != nil && !errors.Is(err, os.ErrNotExist) {
		m.log().Warn("store: the old delta log could not be removed (it is not replayed)", "err", err)
	}
	m.deltaSize = 0
	db, err := Open(m.Path)
	if db == nil {
		m.openErr = err.Error()
		m.log().Warn("store: the database written whole could not be opened again - the data stays in memory", "err", err)
	}
	m.db = db
	for _, f := range marks {
		f()
	}
	now := time.Now()
	m.full, m.lastSync, m.lastErr, m.lastFull, m.wroteFull = false, now, "", now, true
	return nil
}

// fullDue says whether the weekly full write is due: FullEvery since the last one, or a last one
// stamped ahead of the clock by more than FutureSlack (a clock that was wrong then), which would
// otherwise hold the next one off until the clock caught up.
func (m *Manager) fullDue() bool {
	now := time.Now()
	return now.Sub(m.lastFull) >= m.fullEvery() || Future(m.lastFull, now)
}

// newGen is a random generation other than old and 0.
func newGen(old uint64) uint64 {
	for {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return old + 1
		}
		if g := binary.BigEndian.Uint64(b[:]); g != 0 && g != old {
			return g
		}
	}
}

// Run writes at the interval (ram-sync: everything; persistent: what was deferred) and, in
// persistent mode, KickDelay after a kick, until ctx ends; then it writes what is pending and
// closes the file. Done is closed after that.
func (m *Manager) Run(ctx context.Context) {
	defer close(m.done)
	t := time.NewTimer(time.Minute)
	defer t.Stop()
	for {
		m.mu.Lock()
		wait := time.Minute
		if m.db != nil && !m.nextSync.IsZero() {
			wait = max(time.Until(m.nextSync), time.Second)
		}
		if !m.kickAt.IsZero() {
			wait = min(wait, max(time.Until(m.kickAt), 0))
		}
		m.mu.Unlock()
		t.Reset(wait)
		select {
		case <-ctx.Done():
			m.mu.Lock()
			if m.db != nil {
				if m.effective() == ModeRAMSync && m.ms.mirror != nil {
					// the stop's copy to the USB stick (task 229) is of the whole file (task 196)
					if m.fullWriteLocked() == nil {
						m.copyLocked()
					}
				} else {
					_ = m.writeLocked(false)
				}
				if err := m.db.Close(); err != nil {
					m.log().Warn("store: closing the database", "err", err)
				}
				m.db = nil
			}
			m.mu.Unlock()
			return
		case <-m.changed:
		case <-m.kick:
			m.mu.Lock()
			if m.effective() == ModePersistent && m.kickAt.IsZero() {
				m.kickAt = time.Now().Add(m.kickDelay())
			}
			m.mu.Unlock()
		case <-t.C:
			m.mu.Lock()
			now := time.Now()
			if !m.kickAt.IsZero() && !now.Before(m.kickAt) {
				m.kickAt = time.Time{}
				if m.effective() == ModePersistent {
					_ = m.writeLocked(true)
				}
			}
			if m.db != nil && m.effective() != ModeRAM && !m.nextSync.IsZero() && !now.Before(m.nextSync) {
				// task 196: ram-sync's interval appends what changed - the state store's
				// timestamp-only refreshes wait for the full write and the stop (urgent)
				if m.writeLocked(m.effective() == ModeRAMSync) == nil && m.wroteFull && m.effective() == ModeRAMSync {
					m.copyLocked() // the copy to the USB stick after a full write (tasks 229, 196)
				}
				if m.db != nil {
					m.nextSync = now.Add(m.interval)
				}
			}
			m.mu.Unlock()
		}
	}
}

// VolatileEvery is how often occulited's other volatile data - the tokens' and logins' last use in
// users.json - is written, following this setting (task 161): the interval, or -1 for ram, which
// writes at a clean stop only. In persistent mode the interval is the one its deferred writes use.
func (m *Manager) VolatileEvery() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.effective() == ModeRAM {
		return -1
	}
	return m.interval
}

// Done is closed once Run has written and closed the file at its end.
func (m *Manager) Done() <-chan struct{} { return m.done }

// Status is the API's view.
type Status struct {
	Mode string `json:"mode"`
	// Location is the setting as stored (task 228's id + folder shape), "" = DefaultLocation
	Location        string     `json:"location"`
	DefaultLocation string     `json:"default_location"`
	SyncInterval    string     `json:"sync_interval"`
	DefaultMode     string     `json:"default_mode"`
	DefaultInterval string     `json:"default_sync_interval"`
	Intervals       []string   `json:"sync_intervals"`
	Platform        string     `json:"platform"`
	Effective       string     `json:"effective"`
	Open            bool       `json:"open"`
	Path            string     `json:"path"`
	Size            int64      `json:"size"`
	Rows            int        `json:"rows_per_series"`
	LastSync        *time.Time `json:"last_sync"`
	LastSyncError   string     `json:"last_sync_error,omitempty"`
	NextSync        *time.Time `json:"next_sync"`
	Error           string     `json:"error,omitempty"`
	// DeltaSize is the delta log's length in bytes (task 196: what ram-sync appended since the
	// last full write), LastFull that full write (stored in the file since task 208)
	DeltaSize int64      `json:"delta_size"`
	LastFull  *time.Time `json:"last_full_write"`
	// RadioHistory and SystemHistory say whether the Status page's two histories are recorded
	// (task 196); the caller fills them
	RadioHistory  bool `json:"radio_history"`
	SystemHistory bool `json:"system_history"`
	// Kept is how many things each counting keeper holds, by bucket: the state store's
	// datapoints, the datapoint history's series
	Kept map[string]int `json:"kept"`
	// Copy is the snapshot on a USB stick (task 229); absent without one
	Copy *CopyStatus `json:"copy,omitempty"`
}

// Status reports the mode, the file and the last write. interval is what the configuration
// says (empty = the default), so the form shows what is stored.
func (m *Manager) Status(interval, location string) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Status{Mode: m.mode, Location: location, DefaultLocation: DefaultLocation, SyncInterval: interval, DefaultMode: DefaultMode(m.Platform), DefaultInterval: DefaultIntervalFor(m.Platform), DeltaSize: m.deltaSize, Intervals: Intervals, Platform: m.Platform, Effective: m.effective(), Open: m.db != nil, Path: m.Path, Rows: m.Rows, LastSyncError: m.lastErr, Error: m.openErr}
	if st.Rows <= 0 {
		st.Rows = DefaultRows
	}
	if m.db != nil {
		st.Size = m.db.Size()
	}
	if !m.lastSync.IsZero() {
		t := m.lastSync
		st.LastSync = &t
	}
	if !m.lastFull.IsZero() {
		t := m.lastFull
		st.LastFull = &t
	}
	if !m.nextSync.IsZero() && m.db != nil {
		t := m.nextSync
		st.NextSync = &t
	}
	st.Copy = m.copyStatusLocked()
	st.Kept = map[string]int{}
	for _, k := range m.keepers {
		if c, ok := k.(Counter); ok {
			st.Kept[k.Bucket()] = c.Count()
		}
	}
	for _, k := range m.entries {
		if c, ok := k.(Counter); ok {
			st.Kept[k.Bucket()] = c.Count()
		}
	}
	return st
}
