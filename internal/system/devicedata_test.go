package system

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobbyquaker/occulited/internal/manifest"
	"github.com/hobbyquaker/occulited/internal/priv"
)

const hbDesc = `<?xml version="1.0" encoding="iso-8859-1"?><device version="2"><supported_types><type name="HB-A" id="HB-A"><parameter index="10.0" size="2.0" const_value="0xF001"/></type></supported_types></device>`

func deviceDataRoot(t *testing.T) Root {
	t.Helper()
	return rootWith(t, map[string]string{
		"proc/self/mountinfo": "30 20 0:40 / /firmware/rftypes rw - overlay overlay rw\n31 20 0:41 / /www/config/img/devices/50 rw - overlay overlay rw\n32 20 0:42 / /www/config/img/devices/250 rw - overlay overlay rw\n",
		"usr/local/etc/config/extensions/rftypes/image-names":           "rf_s.xml\n",
		"firmware/rftypes/rf_s.xml":                                     strings.Replace(strings.Replace(hbDesc, "HB-A", "HM-S", -1), "0xF001", "0x0001", 1),
		"usr/local/etc/config/addon-policy/hb.manifest.json":            `{"format":1,"id":"hb","name":"HB","runtime":{},"devices":{"rftypes":"homebrew/rftypes","images":"homebrew/img/devices"}}`,
		"usr/local/etc/occulite/staging/devicedata-hb/rftypes/hb-a.xml": hbDesc,
		"usr/local/etc/occulite/staging/devicedata-hb/img/250/hb-a.png": "\x89PNG\r\n\x1a\nx",
		"www/config/img/devices/250/stock.png":                          "\x89PNG\r\n\x1a\nx",
	})
}

func TestSyncAddonDeviceData(t *testing.T) {
	r := deviceDataRoot(t)
	svc := &resetServices{list: []Service{{ID: "rfd", Running: true}}}
	src := filepath.Join(string(r), StagingDir, "devicedata-hb")
	lines := syncAddonDeviceData(context.Background(), r, svc, []deviceDataJob{{"hb", src}})
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "devices of hb placed: 1 device description(s) in /firmware/rftypes, 1 picture(s)") || !strings.Contains(joined, "rfd restarted") {
		t.Fatalf("lines:\n%s", joined)
	}
	if len(svc.control) != 1 || svc.control[0] != "rfd restart" {
		t.Fatalf("control %v", svc.control)
	}
	list := r.AddonDeviceDataList()
	if len(list) != 1 || list[0].ID != "hb" || list[0].RFTypes != 1 || list[0].Pictures != 1 || list[0].DeviceTypes[0] != "HB-A" {
		t.Fatalf("list %+v", list)
	}
	d := r.DeviceDescriptions()
	if len(d.Addons) != 1 || !d.Pictures {
		t.Fatalf("device descriptions %+v", d)
	}
	// again: nothing changed, no restart
	svc.control = nil
	if lines := syncAddonDeviceData(context.Background(), r, svc, []deviceDataJob{{"hb", src}}); len(lines) != 0 || len(svc.control) != 0 {
		t.Fatalf("unchanged: %v %v", lines, svc.control)
	}
	// the start's prune leaves an installed addon alone
	if jobs := r.pruneJobs(); len(jobs) != 0 {
		t.Fatalf("prune of an installed addon: %v", jobs)
	}
	// uninstalled (no stored manifest): the prune removes it, rfd does not run now
	if err := os.Remove(filepath.Join(string(r), AddonPolicyDir, "hb"+AddonManifestSuffix)); err != nil {
		t.Fatal(err)
	}
	svc.list = []Service{{ID: "rfd", Running: false}}
	lines = syncAddonDeviceData(context.Background(), r, svc, r.pruneJobs())
	joined = strings.Join(lines, "\n")
	if !strings.Contains(joined, "devices of hb removed") || !strings.Contains(joined, "rfd does not run") || len(svc.control) != 0 {
		t.Fatalf("prune:\n%s %v", joined, svc.control)
	}
	if _, err := os.Lstat(filepath.Join(string(r), "firmware/rftypes/hb-a.xml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the description stayed")
	}
	if r.AddonDeviceDataList() != nil || r.deviceDataIDs() != nil {
		t.Fatal("records stayed")
	}
}

func TestSyncAddonDeviceDataRefusalAndRestartFailure(t *testing.T) {
	r := deviceDataRoot(t)
	src := filepath.Join(string(r), StagingDir, "devicedata-hb")
	if err := os.WriteFile(filepath.Join(src, "rftypes/hb-a.xml"), []byte("<x"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines := syncAddonDeviceData(context.Background(), r, nil, []deviceDataJob{{"hb", src}})
	if len(lines) != 1 || !strings.Contains(lines[0], "not placed: ") {
		t.Fatalf("%v", lines)
	}
	if err := os.WriteFile(filepath.Join(src, "rftypes/hb-a.xml"), []byte(hbDesc), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := &resetServices{list: []Service{{ID: "rfd", Running: true}}, err: errors.New("boom")}
	lines = syncAddonDeviceData(context.Background(), r, svc, []deviceDataJob{{"hb", src}})
	if !strings.Contains(strings.Join(lines, "\n"), "rfd could not be restarted (boom)") {
		t.Fatalf("%v", lines)
	}
	if got := restartRFD(context.Background(), nil); !strings.Contains(got, "next start") {
		t.Fatal(got)
	}
	if got := restartRFD(context.Background(), listErr{}); !strings.Contains(got, "next start") {
		t.Fatal(got)
	}
	if rootOrSlash("") != "/" || rootOrSlash("/x") != "/x" {
		t.Fatal("rootOrSlash")
	}
	// a record that does not parse is not listed; a lone fragment still counts as the addon's
	_ = os.WriteFile(filepath.Join(string(r), priv.DeviceDataDir, "zz.json"), []byte("{"), 0o644)
	_ = os.WriteFile(filepath.Join(string(r), priv.DeviceDataDir, "yy.devdb.tcl"), []byte(""), 0o644)
	if l := r.AddonDeviceDataList(); len(l) != 1 {
		t.Fatalf("%+v", l)
	}
	if ids := r.deviceDataIDs(); strings.Join(ids, ",") != "hb,yy,zz" {
		t.Fatalf("%v", ids)
	}
}

type listErr struct{}

func (listErr) List() ([]Service, error)                                { return nil, errors.New("no") }
func (listErr) Control(context.Context, string, string) (string, error) { return "", nil }

// The install's two steps: the devices block taken out of the archive before the installer, placed
// after it for the addon whose manifest was applied; an update without the block takes it away.
func TestDeviceDataInstallSteps(t *testing.T) {
	r := deviceDataRoot(t)
	var calls []string
	a := NewSystemdAddons(r, SystemdServices{Root: r, Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil, nil
	}})
	m := &manifest.Manifest{ID: "hb", Devices: &manifest.Devices{RFTypes: "homebrew/rftypes", Images: "homebrew/img/devices"}}
	arch := tgz(t, map[string]string{"homebrew/rftypes/hb-a.xml": hbDesc, "homebrew/img/devices/250/hb-a.png": "\x89PNG\r\n\x1a\nx", "update_script": "#!/bin/sh\n"})
	src, err := stageDeviceData(r, m, arch)
	if err != nil || !strings.HasSuffix(src, "staging/devicedata-hb") {
		t.Fatalf("%q %v", src, err)
	}
	// not applied (the installer touched another addon): nothing placed, the staging gone
	if out := a.deviceDataAfterInstall(context.Background(), m, src, nil, []string{"other"}); out != "" {
		t.Fatalf("not applied: %q", out)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("the staging stayed")
	}
	src, _ = stageDeviceData(r, m, arch)
	out := a.deviceDataAfterInstall(context.Background(), m, src, nil, []string{"hb"})
	if !strings.Contains(out, "[system] devices of hb placed: 1 device description(s) in /firmware/rftypes, 1 picture(s)") {
		t.Fatalf("applied: %q", out)
	}
	if _, err := os.Stat(filepath.Join(string(r), "firmware/rftypes/hb-a.xml")); err != nil {
		t.Fatal(err)
	}
	// a broken block in the package: said, nothing changed
	if out := a.deviceDataAfterInstall(context.Background(), m, "", errors.New("devices.rftypes \"x\" is not in the package"), []string{"hb"}); !strings.Contains(out, "not placed: devices.rftypes") {
		t.Fatalf("stage error: %q", out)
	}
	// an update without the block: removed
	if out := a.deviceDataAfterInstall(context.Background(), &manifest.Manifest{ID: "hb"}, "", nil, []string{"hb"}); !strings.Contains(out, "devices of hb removed") {
		t.Fatalf("update without devices: %q", out)
	}
	// no block, no manifest: nothing staged
	if src, err := stageDeviceData(r, &manifest.Manifest{ID: "hb"}, arch); src != "" || err != nil {
		t.Fatal("staged without a block")
	}
	if src, err := stageDeviceData(r, nil, arch); src != "" || err != nil {
		t.Fatal("staged without a manifest")
	}
	// a block the archive does not hold: an error, no staging left
	if src, err := stageDeviceData(r, &manifest.Manifest{ID: "hb", Devices: &manifest.Devices{DevDB: "x.tcl"}}, arch); src != "" || err == nil {
		t.Fatalf("missing devdb: %q %v", src, err)
	}
	if lines := a.PruneAddonDeviceData(context.Background()); len(lines) != 0 {
		t.Fatalf("prune: %v", lines)
	}
	if out := a.syncDeviceDataAfterUninstall(context.Background()); out != "" {
		t.Fatalf("uninstall sync without a gone addon: %q", out)
	}
}

// tgz writes a gzipped tar of the files.
func tgz(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = zw.Close()
	p := filepath.Join(t.TempDir(), "addon.tgz")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
