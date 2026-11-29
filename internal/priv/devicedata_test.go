package priv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func ddDesc(typ, model string) string {
	return `<?xml version="1.0" encoding="iso-8859-1"?><device version="2"><supported_types><type name="` + typ +
		`" id="` + typ + `"><parameter index="10.0" size="2.0" const_value="` + model + `"/></type></supported_types></device>`
}

const ddPNG = "\x89PNG\r\n\x1a\nxx"

// ddStage is where the daemon stages an addon's device data (its state directory's staging/).
const ddStage = "/usr/local/etc/occulite/staging/devicedata-hb"

const ddDevDB = "array set DEV_PATHS {{HB-A} {{50 /config/img/devices/50/hb-a_thumb.png} {250 /config/img/devices/250/hb-a.png}}}\n"

// ddRoot is a fake system: rftypes with one image file, the picture directories, DEVDB.tcl, the
// extension dirs mounted (mountinfo) with their image-names, and an addon "hb"'s device data staged
// in the daemon's staging directory, as the install takes it out of the package.
type ddRoot struct {
	t    *testing.T
	root string
}

func newDDRoot(t *testing.T, picturesMounted bool) ddRoot {
	t.Helper()
	r := ddRoot{t: t, root: t.TempDir()}
	r.write(DeviceDataRFTypesDir+"/rf_s.xml", ddDesc("HM-Sec-SC", "0x002F"))
	r.write("/www/config/img/devices/50/stock_thumb.png", ddPNG)
	r.write("/www/config/img/devices/250/stock.png", ddPNG)
	r.write("/www/config/devdescr/DEVDB.tcl", "array set DEV_PATHS {HM-Sec-SC {{50 /config/img/devices/50/stock_thumb.png} {250 /config/img/devices/250/stock.png}}}\n")
	r.write(DeviceDataExtensionState+"/rftypes/image-names", "rf_s.xml\n")
	r.write(DeviceDataExtensionState+"/www-config-img-devices-50/image-names", "stock_thumb.png\n")
	r.write(DeviceDataExtensionState+"/www-config-img-devices-250/image-names", "stock.png\n")
	mi := "36 25 0:31 / /firmware/rftypes rw,relatime shared:12 - overlay overlay rw\n"
	if picturesMounted {
		mi += "37 25 0:32 / /www/config/img/devices/50 rw - overlay overlay rw\n38 25 0:33 / /www/config/img/devices/250 rw - overlay overlay rw\n"
	}
	r.write("/proc/self/mountinfo", mi)
	r.write(ddStage+"/rftypes/hb-a.xml", ddDesc("HB-A", "0xF001"))
	r.write(ddStage+"/rftypes/hb-a_e_v2.xml", ddDesc("HB-A", "0xF001"))
	r.write(ddStage+"/img/50/hb-a_thumb.png", ddPNG)
	r.write(ddStage+"/img/250/hb-a.png", ddPNG)
	r.write(ddStage+"/devdb.tcl", ddDevDB)
	return r
}

func (r ddRoot) path(p string) string { return filepath.Join(r.root, p) }

func (r ddRoot) write(p, content string) {
	r.t.Helper()
	full := r.path(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r ddRoot) exists(p string) bool {
	_, err := os.Lstat(r.path(p))
	return err == nil
}

func (r ddRoot) apply(t *testing.T) DeviceDataResult {
	t.Helper()
	res, err := Local{}.AddonDeviceData(r.root, "hb", r.path(ddStage))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestAddonDeviceDataPlacesAndRemoves(t *testing.T) {
	r := newDDRoot(t, true)
	res := r.apply(t)
	if res.Action != "placed" || res.RFTypes != 2 || res.Pictures != 2 || res.Entries != 1 || !res.RFTypesChanged || len(res.Notes) != 0 {
		t.Fatalf("first apply %+v", res)
	}
	for _, p := range []string{"/firmware/rftypes/hb-a.xml", "/firmware/rftypes/hb-a_e_v2.xml", "/www/config/img/devices/50/hb-a_thumb.png", "/www/config/img/devices/250/hb-a.png"} {
		fi, err := os.Lstat(r.path(p))
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o644 {
			t.Fatalf("%s: %v %v", p, fi, err)
		}
	}
	frag, err := os.ReadFile(r.path(DeviceDataDir + "/hb" + DeviceDataDevDBSuffix))
	if err != nil || !strings.Contains(string(frag), "{HB-A} {{50 /config/img/devices/50/hb-a_thumb.png} {250 /config/img/devices/250/hb-a.png}}") {
		t.Fatalf("fragment %s %v", frag, err)
	}
	rec := ReadDeviceDataRecord(r.root, "hb")
	if rec == nil || len(rec.RFTypes) != 2 || !slices.Equal(rec.DeviceTypes, []string{"HB-A"}) || len(rec.Pictures["50"]) != 1 {
		t.Fatalf("record %+v", rec)
	}
	// unchanged: kept, rfd need not restart
	if res := r.apply(t); res.Action != "kept" || res.RFTypesChanged {
		t.Fatalf("second apply %+v", res)
	}
	// the staged copy changes afterwards: what rfd reads stays the checked one until the next apply
	r.write(ddStage+"/rftypes/hb-a.xml", "<broken")
	if b, _ := os.ReadFile(r.path("/firmware/rftypes/hb-a.xml")); !strings.Contains(string(b), "HB-A") {
		t.Fatal("the placed copy followed the addon's file")
	}
	// an update with a broken description changes nothing
	if _, err := (Local{}).AddonDeviceData(r.root, "hb", r.path(ddStage)); err == nil || !strings.Contains(err.Error(), "well-formed") {
		t.Fatalf("broken update: %v", err)
	}
	if b, _ := os.ReadFile(r.path("/firmware/rftypes/hb-a.xml")); !strings.Contains(string(b), "HB-A") {
		t.Fatal("a refused update changed the placed file")
	}
	// an update that drops a file and the pictures: those go, the rest stays
	for _, p := range []string{"/rftypes/hb-a.xml", "/img", "/devdb.tcl"} {
		if err := os.RemoveAll(r.path(ddStage + p)); err != nil {
			t.Fatal(err)
		}
	}
	res = r.apply(t)
	if res.Action != "placed" || res.RFTypes != 1 || res.Pictures != 0 || res.Entries != 0 || !res.RFTypesChanged {
		t.Fatalf("update %+v", res)
	}
	if r.exists("/firmware/rftypes/hb-a.xml") || !r.exists("/firmware/rftypes/hb-a_e_v2.xml") || r.exists("/www/config/img/devices/250/hb-a.png") || r.exists(DeviceDataDir+"/hb"+DeviceDataDevDBSuffix) {
		t.Fatal("update left or took the wrong files")
	}
	// a removal takes it all, the image's files stay
	res, err = Local{}.AddonDeviceData(r.root, "hb", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "removed" || !res.RFTypesChanged {
		t.Fatalf("removal %+v", res)
	}
	if r.exists("/firmware/rftypes/hb-a_e_v2.xml") || r.exists(DeviceDataDir+"/hb.json") || !r.exists("/firmware/rftypes/rf_s.xml") || !r.exists("/www/config/img/devices/250/stock.png") {
		t.Fatal("removal")
	}
	if res, _ := (Local{}).AddonDeviceData(r.root, "hb", ""); res.Action != "none" {
		t.Fatalf("nothing to do %+v", res)
	}
	// an empty staging directory places nothing and is "none" without a record
	if err := os.RemoveAll(r.path(ddStage)); err != nil {
		t.Fatal(err)
	}
	r.write(ddStage+"/.keep", "")
	if res := r.apply(t); res.Action != "none" {
		t.Fatalf("empty stage %+v", res)
	}
}

func TestAddonDeviceDataRefusesCollisions(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r ddRoot)
		want  string
	}{
		{"image name", func(r ddRoot) { r.write(ddStage+"/rftypes/rf_s.xml", ddDesc("HB-Z", "0xF0FF")) }, "image's /firmware/rftypes"},
		{"stock type id", func(r ddRoot) { r.write(ddStage+"/rftypes/hb-b.xml", ddDesc("HM-Sec-SC", "0xF0FE")) }, "supports already"},
		{"stock model id", func(r ddRoot) { r.write(ddStage+"/rftypes/hb-b.xml", ddDesc("HB-B", "0x002f")) }, "model id"},
		{"another addon's file", func(r ddRoot) { r.write("/firmware/rftypes/hb-a.xml", ddDesc("HB-A", "0xF001")) }, "not this addon's"},
		{"another addon's type", func(r ddRoot) { r.write("/firmware/rftypes/jp-x.xml", ddDesc("HB-A", "0xF777")) }, "jp-x.xml"},
		{"image picture", func(r ddRoot) { r.write(ddStage+"/img/250/stock.png", ddPNG) }, "picture of the image"},
		{"foreign picture", func(r ddRoot) { r.write("/www/config/img/devices/50/hb-a_thumb.png", ddPNG) }, "not this addon's"},
		{"devdb stock type", func(r ddRoot) {
			r.write(ddStage+"/devdb.tcl", "array set DEV_PATHS {HM-Sec-SC {{250 /config/img/devices/250/hb-a.png}}}")
		}, "DEVDB.tcl"},
		{"devdb other addon", func(r ddRoot) {
			r.write(DeviceDataDir+"/tm"+DeviceDataDevDBSuffix, "array set DEV_PATHS {{HB-A} {{50 /config/img/devices/50/x.png}}}\n")
		}, "the addon tm"},
		{"rftypes not writable", func(r ddRoot) { r.write("/proc/self/mountinfo", "") }, "not writable"},
		{"no stage", func(r ddRoot) {
			if err := os.RemoveAll(r.path(ddStage)); err != nil {
				r.t.Fatal(err)
			}
		}, "staged device data"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newDDRoot(t, true)
			c.setup(r)
			_, err := Local{}.AddonDeviceData(r.root, "hb", r.path(ddStage))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if r.exists("/firmware/rftypes/hb-a_e_v2.xml") || r.exists(DeviceDataDir+"/hb.json") {
				t.Fatal("a refused set placed something")
			}
		})
	}
}

func TestAddonDeviceDataWithoutPictureDirs(t *testing.T) {
	r := newDDRoot(t, false)
	res := r.apply(t)
	if res.Action != "placed" || res.Pictures != 0 || res.RFTypes != 2 || len(res.Notes) != 3 {
		t.Fatalf("%+v", res)
	}
	// the entry's pictures are not there: the entry is left out too
	if r.exists(DeviceDataDir+"/hb"+DeviceDataDevDBSuffix) || !strings.Contains(strings.Join(res.Notes, "|"), "entry of HB-A left out") {
		t.Fatalf("notes %v", res.Notes)
	}
	// an entry pointing at a picture of the image is kept although the directory is not writable
	r.write(ddStage+"/devdb.tcl", "array set DEV_PATHS {HB-A {{250 /config/img/devices/250/stock.png}}}")
	if res := r.apply(t); res.Entries != 1 {
		t.Fatalf("stock picture entry %+v", res)
	}
}

func TestAddonDeviceDataKeepsAnImageNameOnRemoval(t *testing.T) {
	r := newDDRoot(t, true)
	r.apply(t)
	// a later image brought hb-a.xml itself: the removal leaves the name (a removal through the
	// overlay would hide the image's file)
	r.write(DeviceDataExtensionState+"/rftypes/image-names", "rf_s.xml\nhb-a.xml\n")
	res, err := Local{}.AddonDeviceData(r.root, "hb", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "removed" || !r.exists("/firmware/rftypes/hb-a.xml") || r.exists("/firmware/rftypes/hb-a_e_v2.xml") || len(res.Notes) != 1 {
		t.Fatalf("%+v", res)
	}
	// a removal without a record is nothing
	if res, err := (Local{}).AddonDeviceData(r.root, "hb", ""); err != nil || res.Action != "none" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := (Local{}).AddonDeviceData(r.root, "../x", ""); err == nil {
		t.Fatal("bad id")
	}
}

func TestAddonDeviceDataServerBoundary(t *testing.T) {
	r := newDDRoot(t, true)
	s := &Server{Policy: Policy{Root: r.root, StagingDirs: []string{"/usr/local/etc/occulite/staging"}}}
	if res, ok := s.doAddonDeviceData(request{Op: "other"}); ok || res.OK {
		t.Fatal("other op handled")
	}
	src := r.path(ddStage)
	if res, _ := s.doAddonDeviceData(request{Op: opAddonDeviceData, Name: "../x", Path: r.root, Src: src}); res.OK {
		t.Fatal("bad id served")
	}
	if res, _ := s.doAddonDeviceData(request{Op: opAddonDeviceData, Name: "hb", Path: "/", Src: src}); res.OK {
		t.Fatal("another root served")
	}
	// only from the staging directory: never an addon's tree
	r.write("/usr/local/addons/hb/rftypes/hb-a.xml", ddDesc("HB-A", "0xF001"))
	if res, _ := s.doAddonDeviceData(request{Op: opAddonDeviceData, Name: "hb", Path: r.root, Src: r.path("/usr/local/addons/hb")}); res.OK || !strings.Contains(res.Error, "staging") {
		t.Fatalf("an addon's tree served: %+v", res)
	}
	res, _ := s.doAddonDeviceData(request{Op: opAddonDeviceData, Name: "hb", Path: r.root + "/", Src: src})
	var out DeviceDataResult
	if !res.OK || json.Unmarshal(res.Stdout, &out) != nil || out.Action != "placed" {
		t.Fatalf("%+v %+v", res, out)
	}
	r.write(ddStage+"/rftypes/hb-a.xml", "<x")
	if res, _ := s.doAddonDeviceData(request{Op: opAddonDeviceData, Name: "hb", Path: r.root, Src: src}); res.OK || !strings.Contains(res.Error, "well-formed") {
		t.Fatalf("refusal %+v", res)
	}
	if ExtensionStateName("/firmware/rftypes") != "rftypes" || ExtensionStateName("/www/config/img/devices/50") != "www-config-img-devices-50" {
		t.Fatal("ExtensionStateName")
	}
}
