package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hobbyquaker/occulited/internal/config"
	"github.com/hobbyquaker/occulited/internal/devstate"
	"github.com/hobbyquaker/occulited/internal/health"
	"github.com/hobbyquaker/occulited/internal/store"
	"github.com/hobbyquaker/occulited/internal/syshist"
)

// task 195: the history list's setting is kept in occulited.json beside the mode, and a change
// of the mode keeps it.
func TestDataStoreHistorySetting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "occulited.json")
	if err := config.Save(path, config.Default()); err != nil {
		t.Fatal(err)
	}
	h := &devstate.History{}
	m := &store.Manager{Path: filepath.Join(dir, "data", "occulited.db"), Platform: "rpi4"}
	m.Register(h)
	m.Start("ram", "")
	var every []time.Duration
	d := &dataStore{path: path, stateDir: dir, m: m, h: h, applied: func(e time.Duration) { every = append(every, e) }}
	if err := d.SetHistory([]string{"DOOR_STATE"}, []string{"PRESS_LONG"}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetHistory([]string{"no good"}, nil); err == nil {
		t.Error("a bad name was taken")
	}
	v := d.History()
	if v.Datapoints["DOOR_STATE"] != devstate.ShapeEvent || v.Datapoints["PRESS_LONG"] != "" || len(v.Add) != 1 || len(v.Remove) != 1 || len(v.Defaults) != len(devstate.HistoryDefaults) || v.RowsPerSeries != 500 {
		t.Errorf("view %+v", v)
	}
	if err := d.Set("ram", "6h", ""); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load(path)
	if len(cfg.Store.HistoryAdd) != 1 || cfg.Store.SyncInterval != "6h" {
		t.Errorf("the mode's save lost the list: %+v", cfg.Store)
	}
	// occulited task 161: the tokens' last use follows - only at a stop for ram, the interval else
	if err := d.Set("ram-sync", "5min", ""); err != nil {
		t.Fatal(err)
	}
	if err := d.Set("ram-sync", "4min", ""); err == nil {
		t.Error("4min was taken")
	}
	if len(every) != 2 || every[0] != -1 || every[1] != 5*time.Minute {
		t.Errorf("applied %v", every)
	}
}

// occulited task 196: store.radio_history and store.system_history are kept in occulited.json (off
// as false, on as no key), each applied to its sampler at once and shown in the status; a switch
// left out stays as it is.
func TestDataStoreHistorySwitches(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "occulited.json")
	if err := config.Save(path, config.Default()); err != nil {
		t.Fatal(err)
	}
	s := &health.Sampler{}
	m := &store.Manager{Path: filepath.Join(dir, "data", "occulited.db"), Platform: "rpi3"}
	m.Register(s)
	m.Start("ram", "")
	sys := &syshist.Sampler{}
	d := &dataStore{path: path, stateDir: dir, m: m, health: s, sys: sys}
	if st := d.Status(); !st.RadioHistory || !st.SystemHistory || st.DefaultInterval != "6h" {
		t.Errorf("status %+v", st)
	}
	off, on := false, true
	if err := d.SetHistories(&off, nil); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load(path)
	if cfg.Store.RadioHistoryOn() || !cfg.Store.SystemHistoryOn() || cfg.Store.SystemHistory != nil || s.Recording() || !sys.History().Recording {
		t.Errorf("radio off: %+v", cfg.Store)
	}
	if st := d.Status(); st.RadioHistory || !st.SystemHistory {
		t.Errorf("status %+v", st)
	}
	if err := d.SetHistories(nil, &off); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := config.Load(path); cfg.Store.RadioHistoryOn() || cfg.Store.SystemHistoryOn() || sys.History().Recording {
		t.Errorf("both off: %+v", cfg.Store)
	}
	// the mode's save keeps them
	if err := d.Set("ram", "1h", ""); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := config.Load(path); cfg.Store.RadioHistoryOn() || cfg.Store.SystemHistoryOn() {
		t.Error("the mode's save lost the switches")
	}
	if err := d.SetHistories(&on, &on); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := config.Load(path); cfg.Store.RadioHistory != nil || cfg.Store.SystemHistory != nil || !s.Recording() || !sys.History().Recording {
		t.Errorf("on: %+v", cfg.Store)
	}
	d.path = filepath.Join(dir, "missing", "x", "occulited.json")
	if err := d.SetHistories(&off, nil); err == nil {
		t.Error("no error without a config")
	}
}
