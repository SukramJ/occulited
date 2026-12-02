package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hobbyquaker/occulited/internal/system"
	"github.com/hobbyquaker/occulited/internal/updatehealth"
	"github.com/hobbyquaker/occulited/internal/warnings"
)

// healthBox is the system an update is checked on: its addons, its services, and a reboot that
// may fail.
type healthBox struct {
	addons    []system.Addon
	services  []system.Service
	rebootErr error
	reboots   int
}

func (b *healthBox) ListAddons(context.Context) ([]system.Addon, error) { return b.addons, nil }
func (b *healthBox) List() ([]system.Service, error)                    { return b.services, nil }
func (b *healthBox) Control(context.Context, string, string) (string, error) {
	return "", nil
}
func (b *healthBox) Install(context.Context, io.Reader) (*system.InstallResult, error) {
	return nil, errors.New("not here")
}
func (b *healthBox) Uninstall(context.Context, string) (system.UninstallResult, error) {
	return system.UninstallResult{}, errors.New("not here")
}
func (b *healthBox) CheckUpdate(context.Context, system.Addon, string) system.UpdateInfo {
	return system.UpdateInfo{}
}
func (b *healthBox) Reboot(context.Context) error { b.reboots++; return b.rebootErr }

// openccu-lite task 532: the install writes down what it expects; the first start after it holds
// the system against that and files the result - shown by GET /system-update, kept in the
// history, a Status warning while something differs and nobody has acknowledged it.
func TestUpdateHealth(t *testing.T) {
	r := fakeRoot(t)
	root := string(r)
	write := func(p, c string) {
		t.Helper()
		full := filepath.Join(root, p)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	version := func(lite string) string {
		return "VERSION=3.89.14\nPRODUCT=ova\nPLATFORM=ova\nVARIANT=lite\nLITE=" + lite + "\n"
	}
	write("VERSION", version("2.1.0-rc.0"))
	write("boot/VERSION", version("2.1.0-rc.0"))
	write("proc/mounts", "/dev/root / ext4 ro,noatime 0 0\n/dev/sda3 /usr/local ext4 rw 0 0\n")
	write("proc/sys/kernel/random/boot_id", "11111111-1111-1111-1111-111111111111\n")
	write("proc/uptime", "500.00 400.00\n")
	write("etc/config/ids", "identity of the radio\n")
	write("etc/config/rfd.conf", "Listen Port = 32001\n")
	write("usr/local/etc/occulite/occulited.json", "{}\n")
	_ = os.MkdirAll(filepath.Join(root, "usr/local/tmp"), 0o755)

	box := &healthBox{
		addons:   []system.Addon{{ID: "hmm", Version: "3.10.1", Running: true}, {ID: "battery", Version: "1.7.0", OneShot: true}, {ID: "stopped", Version: "1"}},
		services: []system.Service{{ID: "rfd", Running: true}, {ID: "old", Failed: true}},
	}
	store := &updatehealth.Store{Dir: t.TempDir()}
	api := &SystemAPI{Root: r, Addons: box, Services: box, Manager: box, UpdateHealth: store}
	mux := http.NewServeMux()
	api.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	health := func() map[string]any {
		t.Helper()
		st, out, _ := do(t, srv, "GET", "/api/system/v1/system-update", "", nil)
		h, _ := out["health"].(map[string]any)
		if st != 200 || h == nil {
			t.Fatalf("GET /system-update: %d %v", st, out)
		}
		return h
	}
	warning := func() *warnings.Warning {
		ws, ok := api.updateHealthWarning(context.Background())
		if !ok {
			t.Fatal("the warning could not be evaluated")
		}
		if len(ws) == 0 {
			return nil
		}
		return &ws[0]
	}

	// before any update: nothing to say
	if h := health(); h["latest"] != nil || h["pending"] != false {
		t.Fatalf("before the first update: %v", h)
	}
	if st, out, _ := do(t, srv, "GET", "/api/system/v1/system-update/history", "", nil); st != 200 || len(out["history"].([]any)) != 0 {
		t.Fatalf("history: %d %v", st, out)
	}
	api.RunUpdateHealth(context.Background(), 0) // nothing waits: returns at once

	// an install whose reboot does not start: nothing stays written down
	if st, out := uploadUpdate(t, srv, "openccu-lite-x86_64-ova-2.1.0-rc.1.zip", firmwareZip(t)); st != 200 {
		t.Fatalf("upload: %d %v", st, out)
	}
	box.rebootErr = errors.New("no reboot today")
	if st, out, _ := do(t, srv, "POST", "/api/system/v1/system-update/install", "{}", nil); st != 200 || out["rebooting"] != false {
		t.Fatalf("install: %d %v", st, out)
	}
	if _, err := store.Pending(); err != updatehealth.ErrNoExpectation {
		t.Fatal("an expectation stayed although the reboot did not start")
	}
	if st, _, _ := do(t, srv, "DELETE", "/api/system/v1/system-update", "", nil); st != 200 {
		t.Fatal("discard")
	}

	// the install: the expectation holds the target of the file's name and the system as it runs
	if st, out := uploadUpdate(t, srv, "openccu-lite-x86_64-ova-2.1.0-rc.1.zip", firmwareZip(t)); st != 200 {
		t.Fatalf("upload: %d %v", st, out)
	}
	box.rebootErr = nil
	if st, out, _ := do(t, srv, "POST", "/api/system/v1/system-update/install", "{}", nil); st != 200 || out["rebooting"] != true {
		t.Fatalf("install: %d %v", st, out)
	}
	e, err := store.Pending()
	if err != nil {
		t.Fatal("no expectation after the install")
	}
	if e.Target != "2.1.0-rc.1" || e.File != "openccu-lite-x86_64-ova-2.1.0-rc.1.zip" || e.BootID != "11111111111111111111111111111111" || e.Before.Version != "2.1.0-rc.0" || e.Before.BootVersion != "2.1.0-rc.0" || !e.Before.RootReadOnly {
		t.Errorf("expectation: %+v", e)
	}
	wantAddons := []updatehealth.Addon{{ID: "battery", Version: "1.7.0", Active: true}, {ID: "hmm", Version: "3.10.1", Active: true}, {ID: "stopped", Version: "1"}}
	if len(e.Before.Addons) != 3 || e.Before.Addons[0] != wantAddons[0] || e.Before.Addons[1] != wantAddons[1] || e.Before.Addons[2] != wantAddons[2] {
		t.Errorf("addons: %+v", e.Before.Addons)
	}
	if e.Before.Configs["/etc/config/ids"] == "" || e.Before.Configs["/etc/config/keys"] != "" || len(e.Before.Failed) != 1 || e.Before.Failed[0] != "old" {
		t.Errorf("configs %v, failed %v", e.Before.Configs, e.Before.Failed)
	}
	// still the same boot (occulited restarted before the reboot): no check, not "pending"
	api.RunUpdateHealth(context.Background(), 0)
	if h := health(); h["latest"] != nil || h["pending"] != false {
		t.Fatalf("checked in the install's own boot: %v", h)
	}

	// the next boot, the new image - and two things are not as they were
	write("proc/sys/kernel/random/boot_id", "22222222-2222-2222-2222-222222222222\n")
	write("VERSION", version("2.1.0-rc.1"))
	write("boot/VERSION", version("2.1.0-rc.1"))
	write("etc/config/rfd.conf", "Listen Port = 32001\nLog Level = 1\n")
	box.addons[0].Running, box.addons[0].Failed = false, true
	box.services = append(box.services, system.Service{ID: "addon-hmm", Failed: true})
	if h := health(); h["pending"] != true {
		t.Errorf("an update waits for its check: %v", h)
	}
	// the boot has not settled: the check waits (here: until the test's context ends)
	write("proc/uptime", "20.00 10.00\n")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	api.RunUpdateHealth(ctx, time.Hour)
	cancel()
	if store.Latest() != nil {
		t.Fatal("checked before the boot had settled")
	}
	write("proc/uptime", "500.00 400.00\n")
	api.RunUpdateHealth(context.Background(), time.Minute)
	l := store.Latest()
	if l == nil || l.OK || l.From != "2.1.0-rc.0" || l.To != "2.1.0-rc.1" || l.Target != "2.1.0-rc.1" {
		t.Fatalf("result: %+v", l)
	}
	want := []updatehealth.Problem{
		{Code: updatehealth.ProblemAddonInactive, Subject: "hmm"},
		{Code: updatehealth.ProblemConfigChanged, Subject: "/etc/config/rfd.conf"},
		{Code: updatehealth.ProblemUnitFailed, Subject: "addon-hmm"},
	}
	if len(l.Problems) != len(want) {
		t.Fatalf("problems: %+v", l.Problems)
	}
	for i := range want {
		if l.Problems[i] != want[i] {
			t.Errorf("problem %d: %+v, want %+v", i, l.Problems[i], want[i])
		}
	}
	h := health()
	latest, _ := h["latest"].(map[string]any)
	if h["pending"] != false || latest == nil || latest["ok"] != false || latest["to"] != "2.1.0-rc.1" || len(latest["problems"].([]any)) != 3 || latest["acknowledged"] != false {
		t.Fatalf("GET /system-update's health: %v", h)
	}
	w := warning()
	if w == nil || w.ID != UpdateHealthID || w.Severity != warnings.SeverityWarning || w.Params["target"] != "2.1.0-rc.1" || w.Params["count"] != 3 || w.Variant == "" {
		t.Fatalf("warning: %+v", w)
	}
	// acknowledged: the result stays in the history, the warning goes
	st, out, _ := do(t, srv, "POST", "/api/system/v1/system-update/history/ack", "{}", nil)
	if st != 200 || out["acknowledged"] != true || out["latest"].(map[string]any)["acknowledged"] != true {
		t.Fatalf("ack: %d %v", st, out)
	}
	if st, out, _ := do(t, srv, "POST", "/api/system/v1/system-update/history/ack", "{}", nil); st != 200 || out["acknowledged"] != false {
		t.Errorf("a second ack: %d %v", st, out)
	}
	if warning() != nil {
		t.Error("the warning stayed after the acknowledgement")
	}
	if _, out, _ := do(t, srv, "GET", "/api/system/v1/system-update/history", "", nil); len(out["history"].([]any)) != 1 {
		t.Errorf("history: %v", out)
	}

	// a clean update after it: ok, no warning, the newest first
	e2 := *e
	e2.Started, e2.Target, e2.BootID = e.Started.Add(time.Hour), "2.1.0-rc.2", "22222222222222222222222222222222"
	e2.Before = api.updateSnapshot(context.Background())
	if err := store.Expect(e2); err != nil {
		t.Fatal(err)
	}
	write("proc/sys/kernel/random/boot_id", "33333333-3333-3333-3333-333333333333\n")
	write("VERSION", version("2.1.0-rc.2"))
	write("boot/VERSION", version("2.1.0-rc.2"))
	api.RunUpdateHealth(context.Background(), 0)
	if l := store.Latest(); l == nil || !l.OK || l.To != "2.1.0-rc.2" || l.Acknowledged {
		t.Fatalf("the clean update: %+v", l)
	}
	if warning() != nil {
		t.Error("a warning for a clean update")
	}
	if _, out, _ := do(t, srv, "GET", "/api/system/v1/system-update/history", "", nil); len(out["history"].([]any)) != 2 || out["history"].([]any)[0].(map[string]any)["to"] != "2.1.0-rc.2" {
		t.Errorf("history: %v", out)
	}
}

// Without a store (a build that has none wired) the routes answer empty and nothing panics.
func TestUpdateHealthWithoutStore(t *testing.T) {
	api := &SystemAPI{Root: fakeRoot(t)}
	mux := http.NewServeMux()
	api.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	if st, out, _ := do(t, srv, "GET", "/api/system/v1/system-update/history", "", nil); st != 200 || len(out["history"].([]any)) != 0 {
		t.Errorf("history: %d %v", st, out)
	}
	if st, out, _ := do(t, srv, "POST", "/api/system/v1/system-update/history/ack", "{}", nil); st != 200 || out["acknowledged"] != false {
		t.Errorf("ack: %d %v", st, out)
	}
	if _, out, _ := do(t, srv, "GET", "/api/system/v1/system-update", "", nil); out["health"] != nil {
		t.Errorf("health: %v", out["health"])
	}
	api.RunUpdateHealth(context.Background(), 0)
	api.expectUpdate(context.Background(), &system.StagedUpdate{File: "x"})
	if ws, ok := api.updateHealthWarning(context.Background()); !ok || len(ws) != 0 {
		t.Errorf("warning: %v %v", ws, ok)
	}
}

// The target of a staged file: the version its image carries, else its name's; the way back to
// OpenCCU has none to compare.
func TestUpdateTarget(t *testing.T) {
	lite := system.Version{Version: "3.89.14", Lite: "2.1.0-rc.0"}
	for _, c := range []struct {
		name    string
		running system.Version
		u       *system.StagedUpdate
		want    string
	}{
		{"nothing staged", lite, nil, ""},
		{"the image's own version wins over the name", lite, &system.StagedUpdate{Version: "9.9.9", Image: &system.ImageInfo{Version: "3.89.14", Lite: "2.1.0-rc.1"}}, "2.1.0-rc.1"},
		{"the name when the image was not read", lite, &system.StagedUpdate{Version: "2.1.0-rc.1"}, "2.1.0-rc.1"},
		{"the way back: an OpenCCU image on openccu-lite", lite, &system.StagedUpdate{Version: "3.89.14.20261001", Image: &system.ImageInfo{Version: "3.89.14.20261001"}}, ""},
		{"OpenCCU to OpenCCU", system.Version{Version: "3.89.8"}, &system.StagedUpdate{Image: &system.ImageInfo{Version: "3.89.14"}}, "3.89.14"},
		{"no name, no image", lite, &system.StagedUpdate{File: "firmwareUpdateFile"}, ""},
	} {
		if got := updateTarget(c.running, c.u); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
