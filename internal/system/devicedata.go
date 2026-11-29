package system

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/hobbyquaker/occulited/internal/devicedata"
	"github.com/hobbyquaker/occulited/internal/manifest"
	"github.com/hobbyquaker/occulited/internal/priv"
)

// An addon's device data (occulited task 200): the manifest's devices block - descriptions, pictures
// and device database entries, paths from the package root - is taken out of the package archive
// before any of the package's code runs (stageDeviceData, into the daemon's staging directory), and
// placed by the privilege helper (priv.AddonDeviceData: the addon's id and that directory) once the
// install applied the manifest; an update without the block takes the addon's device data away, and
// so does the uninstall. rfd reads /firmware/rftypes at its start only, so a change of the descriptions is
// followed by an rfd restart when rfd runs - the way the reset of the device descriptions does it.
// At occulited's start the sync only removes what addons left that are gone while this binary did
// not run; it never places anything then.

// DeviceDataDir is where the helper keeps the records and the DEVDB fragments.
const DeviceDataDir = priv.DeviceDataDir

// AddonDeviceData is one addon's placed device data (its devices block), for the Interfaces page.
type AddonDeviceData struct {
	ID          string   `json:"id"`
	RFTypes     int      `json:"rftypes"`
	Pictures    int      `json:"pictures"`
	Entries     int      `json:"entries"`
	DeviceTypes []string `json:"device_types,omitempty"`
}

// AddonDeviceDataList reads the records: what each addon placed. Sorted by id.
func (r Root) AddonDeviceDataList() []AddonDeviceData {
	entries, err := os.ReadDir(r.join(DeviceDataDir))
	if err != nil {
		return nil
	}
	var out []AddonDeviceData
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), priv.DeviceDataRecordSuffix)
		if !ok || !addonIDRe.MatchString(id) {
			continue
		}
		rec := priv.ReadDeviceDataRecord(string(r), id)
		if rec == nil {
			continue
		}
		a := AddonDeviceData{ID: id, RFTypes: len(rec.RFTypes), Entries: len(rec.Types), DeviceTypes: rec.DeviceTypes}
		for _, p := range rec.Pictures {
			a.Pictures += len(p)
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// deviceDataIDs are the addons with a record or a fragment in DeviceDataDir.
func (r Root) deviceDataIDs() []string {
	entries, err := os.ReadDir(r.join(DeviceDataDir))
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		id, ok := strings.CutSuffix(name, priv.DeviceDataRecordSuffix)
		if !ok {
			id, ok = strings.CutSuffix(name, priv.DeviceDataDevDBSuffix)
		}
		if ok && addonIDRe.MatchString(id) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// deviceDataJob is one helper call: place what src holds for id, or remove id's device data (src "").
type deviceDataJob struct {
	id, src string
}

// stageDeviceData takes a manifest's devices block out of the package archive into a fresh staging
// directory, before the installer runs. "" and nil without a block; on an error the directory is gone.
func stageDeviceData(root Root, m *manifest.Manifest, archive string) (string, error) {
	if m == nil || m.Devices == nil || !addonIDRe.MatchString(m.ID) {
		return "", nil
	}
	dir := root.join(StagingDir + "/devicedata-" + m.ID)
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	spec := devicedata.Spec{RFTypes: m.Devices.RFTypes, Images: m.Devices.Images, DevDB: m.Devices.DevDB}
	if _, err := devicedata.ExtractArchive(archive, spec, dir); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// deviceDataAfterInstall is the step after the installer: for the addon the package's manifest names,
// when the install applied it (the addon is new or touched), its staged device data placed - or, when
// the new version declares none, what an earlier one placed removed. stageErr (the archive's devices
// could not be taken) changes nothing and is said. The staging directory goes either way.
func (a *SystemdAddons) deviceDataAfterInstall(ctx context.Context, m *manifest.Manifest, src string, stageErr error, applied []string) string {
	if src != "" {
		defer os.RemoveAll(src)
	}
	if m == nil || !slices.Contains(applied, m.ID) {
		return ""
	}
	var lines []string
	switch {
	case stageErr != nil:
		slog.Warn("addons: devices refused", "addon", m.ID, "err", stageErr)
		lines = append(lines, fmt.Sprintf("devices of %s not placed: %v", m.ID, stageErr))
	case src != "":
		lines = syncAddonDeviceData(ctx, a.Scripts.Root, a.Systemd, []deviceDataJob{{m.ID, src}})
	case slices.Contains(a.Scripts.Root.deviceDataIDs(), m.ID):
		lines = syncAddonDeviceData(ctx, a.Scripts.Root, a.Systemd, []deviceDataJob{{m.ID, ""}})
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("\n[system] " + l)
	}
	return b.String()
}

// pruneJobs are the removals for the addons with device data and no stored manifest: uninstalled.
func (r Root) pruneJobs() []deviceDataJob {
	var jobs []deviceDataJob
	for _, id := range r.deviceDataIDs() {
		if r.ReadAddonManifest(id) == nil {
			jobs = append(jobs, deviceDataJob{id, ""})
		}
	}
	return jobs
}

// syncAddonDeviceData runs the helper's jobs and restarts rfd when a description changed and rfd
// runs. The answer is the lines for an install's or uninstall's output.
func syncAddonDeviceData(ctx context.Context, root Root, svc ServiceManager, jobs []deviceDataJob) []string {
	var lines []string
	restart := false
	for _, j := range jobs {
		res, err := Priv.AddonDeviceData(string(rootOrSlash(root)), j.id, j.src)
		if err != nil {
			slog.Warn("addons: devices refused", "addon", j.id, "err", err)
			lines = append(lines, fmt.Sprintf("devices of %s not placed: %v", j.id, err))
			continue
		}
		for _, n := range res.Notes {
			slog.Info("addons: devices", "addon", j.id, "note", n)
			lines = append(lines, "devices of "+j.id+": "+n)
		}
		switch res.Action {
		case "placed":
			slog.Info("addons: devices placed", "addon", j.id, "rftypes", res.RFTypes, "pictures", res.Pictures, "entries", res.Entries)
			lines = append(lines, fmt.Sprintf("devices of %s placed: %d device description(s) in /firmware/rftypes, %d picture(s), %d device database entr(y/ies)", j.id, res.RFTypes, res.Pictures, res.Entries))
		case "removed":
			slog.Info("addons: devices removed", "addon", j.id)
			lines = append(lines, "devices of "+j.id+" removed")
		}
		restart = restart || res.RFTypesChanged
	}
	if restart {
		lines = append(lines, restartRFD(ctx, svc))
	}
	return lines
}

// rootOrSlash is the filesystem root the helper is asked about: "/" for the box's empty Root.
func rootOrSlash(r Root) Root {
	if r == "" {
		return "/"
	}
	return r
}

// restartRFD restarts rfd when it runs, for a changed /firmware/rftypes; the line says what happened.
func restartRFD(ctx context.Context, svc ServiceManager) string {
	if svc == nil {
		return "rfd reads the device descriptions at its next start"
	}
	list, err := svc.List()
	if err != nil {
		return "rfd reads the device descriptions at its next start"
	}
	for _, s := range list {
		if s.ID != "rfd" || !s.Running {
			continue
		}
		if _, err := svc.Control(ctx, "rfd", "restart"); err != nil {
			slog.Warn("addons: rfd restart after the device descriptions changed", "err", err)
			return "rfd could not be restarted (" + err.Error() + "): it reads the device descriptions at its next start"
		}
		slog.Info("addons: rfd restarted for the changed device descriptions")
		return "rfd restarted: it reads the device descriptions at its start"
	}
	return "rfd does not run: it reads the device descriptions at its next start"
}

// syncDeviceDataAfterUninstall removes what uninstalled addons left, as "[system] …" lines.
func (a *SystemdAddons) syncDeviceDataAfterUninstall(ctx context.Context) string {
	var b strings.Builder
	for _, l := range syncAddonDeviceData(ctx, a.Scripts.Root, a.Systemd, a.Scripts.Root.pruneJobs()) {
		b.WriteString("\n[system] " + l)
	}
	return b.String()
}

// PruneAddonDeviceData is the sync at occulited's start: what uninstalled addons left goes.
func (a *SystemdAddons) PruneAddonDeviceData(ctx context.Context) []string {
	return syncAddonDeviceData(ctx, a.Scripts.Root, a.Systemd, a.Scripts.Root.pruneJobs())
}
