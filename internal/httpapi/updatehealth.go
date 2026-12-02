package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hobbyquaker/occulited/internal/system"
	"github.com/hobbyquaker/occulited/internal/updatehealth"
	"github.com/hobbyquaker/occulited/internal/warnings"
)

// The check of a system update at the first start after it (openccu-lite task 532): the install
// writes down what it expects and how the system looks (expectUpdate, right before the reboot);
// the first start after it, once the boot has settled, looks again and holds the two against each
// other (RunUpdateHealth). The result is one line in the journal, the newest entry of the update
// history, a notice on the Updates page and - when something differs - a Status warning, until
// the administrator has acknowledged it.

// UpdateHealthID is the Status warning of an update after which something differs.
const UpdateHealthID = "system-update-health"

// updateSettle is how long after the kernel's start the system is looked at: the services and
// the addons have started by then (the lab's slowest board answers after a minute and has its
// addons up after two).
const updateSettle = 3 * time.Minute

// updateSnapshot is the system as it is now, as far as an update must keep it.
func (a *SystemAPI) updateSnapshot(ctx context.Context) updatehealth.Snapshot {
	s := updatehealth.Snapshot{Time: time.Now().UTC(), Version: a.Root.ReadVersion().Full(), BootVersion: a.Root.BootVersion(),
		Addons: []updatehealth.Addon{}, Configs: a.Root.ConfigChecksums(system.UpdateKeptConfigs), Failed: []string{}}
	// a root filesystem that cannot be told counts as read-only: nothing to report
	if ro, known := a.Root.RootReadOnly(); ro || !known {
		s.RootReadOnly = true
	}
	if a.Addons != nil {
		if list, err := a.Addons.ListAddons(ctx); err == nil {
			for _, ad := range list {
				// running, or ran to its end without an error (an addon without a daemon)
				active := (ad.Running || ad.OneShot || ad.Idle) && !ad.Failed
				s.Addons = append(s.Addons, updatehealth.Addon{ID: ad.ID, Version: ad.Version, Active: active})
			}
			sort.Slice(s.Addons, func(i, j int) bool { return s.Addons[i].ID < s.Addons[j].ID })
		}
	}
	if a.Services != nil {
		if list, err := a.Services.List(); err == nil {
			for _, sv := range list {
				if sv.Failed {
					s.Failed = append(s.Failed, sv.ID)
				}
			}
			sort.Strings(s.Failed)
		}
	}
	return s
}

// updateTarget is the version a staged file installs: the one its image carries when the check
// read it, else the one in its name; "" when neither tells.
func updateTarget(running system.Version, u *system.StagedUpdate) string {
	if u == nil {
		return ""
	}
	if u.Image != nil {
		if u.Image.Lite != "" {
			return u.Image.Lite
		}
		// an OpenCCU image on an OpenCCU system; the way back from openccu-lite ends occulited
		if running.Lite == "" {
			return u.Image.Version
		}
		return ""
	}
	return u.Version
}

// expectUpdate writes down what the install that is about to reboot expects. Best effort: an
// update is not held back for its own check.
func (a *SystemAPI) expectUpdate(ctx context.Context, staged *system.StagedUpdate) {
	if a.UpdateHealth == nil || staged == nil {
		return
	}
	e := updatehealth.Expectation{Started: time.Now().UTC(), BootID: a.Root.BootID(), File: staged.File,
		Target: updateTarget(a.Root.ReadVersion(), staged), Before: a.updateSnapshot(ctx)}
	if err := a.UpdateHealth.Expect(e); err != nil {
		slog.Warn("system update: what the update expects could not be written down; it will not be checked after the reboot", "err", err)
	}
}

// uptime is the time since the kernel started; ok false when it cannot be read.
func (a *SystemAPI) uptime() (time.Duration, bool) {
	b, err := os.ReadFile(a.Root.Path("/proc/uptime"))
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, false
	}
	s, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(s * float64(time.Second)), true
}

// RunUpdateHealth checks the update that was installed before this start, if one waits for its
// check: it sleeps until the boot has settled, looks at the system and files the result. It
// returns at once when nothing waits, and when this is still the boot the install was started in
// (occulited restarted before the reboot). settle is updateSettle unless a test shortens it.
func (a *SystemAPI) RunUpdateHealth(ctx context.Context, settle time.Duration) {
	if a.UpdateHealth == nil {
		return
	}
	e, err := a.UpdateHealth.Pending()
	if err != nil {
		return
	}
	boot := a.Root.BootID()
	if e.BootID != "" && e.BootID == boot {
		return
	}
	if settle < 0 {
		settle = updateSettle
	}
	if up, ok := a.uptime(); ok && up < settle {
		select {
		case <-ctx.Done():
			return
		case <-time.After(settle - up):
		}
	}
	r, done, err := a.UpdateHealth.Finish(boot, a.updateSnapshot(ctx))
	if err != nil {
		slog.Warn("system update: the check after the update could not be filed", "err", err)
	}
	if !done {
		return
	}
	target := r.Target
	if target == "" {
		target = r.To
	}
	if r.OK {
		slog.Info("system update: the update to "+target+" succeeded", "from", r.From, "to", r.To, "file", r.File)
		return
	}
	words := make([]string, 0, len(r.Problems))
	for _, p := range r.Problems {
		w := p.Code
		if p.Subject != "" {
			w += " " + p.Subject
		}
		if p.Expected != "" || p.Found != "" {
			w += " (expected " + p.Expected + ", found " + p.Found + ")"
		}
		words = append(words, w)
	}
	slog.Warn("system update: after the update to "+target+" something differs: "+strings.Join(words, "; "), "from", r.From, "to", r.To, "file", r.File, "problems", len(r.Problems))
}

// updateHealthView is what GET /system-update says about the last update.
type updateHealthView struct {
	// Latest is the newest update's result, null before the first one that was checked.
	Latest *updatehealth.Result `json:"latest"`
	// Pending: an update was installed and its check has not run yet (it runs a few minutes
	// after the start).
	Pending bool `json:"pending"`
}

func (a *SystemAPI) updateHealthView() *updateHealthView {
	if a.UpdateHealth == nil {
		return nil
	}
	v := &updateHealthView{Latest: a.UpdateHealth.Latest()}
	if e, err := a.UpdateHealth.Pending(); err == nil && e.BootID != a.Root.BootID() {
		v.Pending = true
	}
	return v
}

// systemUpdateHistory is GET /system-update/history: the updates' results, the newest first.
func (a *SystemAPI) systemUpdateHistory(w http.ResponseWriter, _ *http.Request) {
	if a.UpdateHealth == nil {
		writeJSON(w, 200, map[string]any{"history": []updatehealth.Result{}})
		return
	}
	writeJSON(w, 200, map[string]any{"history": a.UpdateHealth.History()})
}

// systemUpdateHistoryAck is POST /system-update/history/ack: the newest result has been seen -
// the Updates page's notice and the Status warning go.
func (a *SystemAPI) systemUpdateHistoryAck(w http.ResponseWriter, _ *http.Request) {
	if a.UpdateHealth == nil {
		writeJSON(w, 200, map[string]any{"acknowledged": false, "latest": nil})
		return
	}
	done, err := a.UpdateHealth.Ack()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: "write-failed", Message: err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"acknowledged": done, "latest": a.UpdateHealth.Latest()})
}

// system-update-health (openccu-lite task 532): the last update left something that differs from
// before it - another version than the one it was to install, an addon that is gone or does not
// run, a configuration file that changed, a unit that failed. The variant is the update's start,
// so the next update's warning is a new one; it clears when the administrator acknowledges the
// result on the Updates page, or with the next update that leaves nothing.
func (a *SystemAPI) updateHealthWarning(context.Context) ([]warnings.Warning, bool) {
	if a.UpdateHealth == nil {
		return nil, true
	}
	r := a.UpdateHealth.Latest()
	if r == nil || r.OK || r.Acknowledged {
		return nil, true
	}
	target := r.Target
	if target == "" {
		target = r.To
	}
	return []warnings.Warning{{ID: UpdateHealthID, Variant: r.Started.UTC().Format(time.RFC3339), Severity: warnings.SeverityWarning,
		Href: "/system/updates#system-update", Params: map[string]any{"target": target, "running": r.To, "count": len(r.Problems)}}}, true
}
