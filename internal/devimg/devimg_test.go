package devimg

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// the shape of the catalogue's DEV_PATHS line, as OpenCCU's DEVDB.tcl writes it
const sample = `#!/bin/tclsh
set DEV_LIST {HmIP-WRC2 HM-CC-TC {ZEL STG RM FWT}}
array set DEV_DESCRIPTION {HmIP-WRC2 HmIP-WRC2 HM-CC-TC HM-CC-TC}
array set DEV_PATHS       {HmIP-WRC2 {{50 /config/img/devices/50/112_hmip-wrc2_thumb.png} {250 /config/img/devices/250/112_hmip-wrc2.png}} {ZEL STG RM FWT} {{50 /config/img/devices/50/42_hm-cc-tc_thumb.png} {250 /config/img/devices/250/42_hm-cc-tc.png}} HM-CC-TC {{50 /config/img/devices/50/42_hm-cc-tc_thumb.png} {250 /config/img/devices/250/42_hm-cc-tc.png}} EVIL {{50 /config/img/devices/50/../../x.png}} OTHER {{50 /etc/passwd}}}
array set DEV_HIGHLIGHT   {HmIP-WRC2 {{"2" 4 0.540 0.366 0.04 0.044}}}
`

func TestParse(t *testing.T) {
	m := Parse(sample)
	if len(m) != 3 || m["HmIP-WRC2"] != "/config/img/devices/50/112_hmip-wrc2_thumb.png" || m["ZEL STG RM FWT"] != "/config/img/devices/50/42_hm-cc-tc_thumb.png" {
		t.Fatalf("%v", m)
	}
	for _, bad := range []string{"", "array set DEV_PATHS", "array set DEV_PATHS {HmIP-WRC2 {{50 /x}"} {
		if len(Parse(bad)) != 0 {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestCatalog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "DEVDB.tcl")
	c := &Catalog{Path: p}
	if c.Image("HmIP-WRC2") != "" {
		t.Fatal("a picture without the file")
	}
	if err := os.WriteFile(p, []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}
	if c.Image("HmIP-WRC2") == "" || c.Image("HMIP-WRC2") != c.Image("HmIP-WRC2") || c.Image("") != "" || c.Image("HmIP-NONE") != "" {
		t.Fatalf("lookups: %q %q", c.Image("HmIP-WRC2"), c.Image("HMIP-WRC2"))
	}
	// a changed file is read again
	_ = os.WriteFile(p, []byte(`array set DEV_PATHS {HmIP-PDT {{50 /config/img/devices/50/pdt.png}}}`), 0o644)
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(p, later, later)
	if c.Image("HmIP-PDT") != "/config/img/devices/50/pdt.png" || c.Image("HmIP-WRC2") != "" {
		t.Fatal("the changed catalogue was not read")
	}
	if (&Catalog{}).Image("x") != "" && os.Getenv("CI") == "" {
		t.Log("the default path exists on this machine")
	}
}

// The addons' fragments add types the image's catalogue does not know (occulited task 200); a type
// of the catalogue is never taken from a fragment, and a new or changed fragment is read again.
func TestFragments(t *testing.T) {
	dir := t.TempDir()
	cat := filepath.Join(dir, "DEVDB.tcl")
	frags := filepath.Join(dir, "frag")
	if err := os.MkdirAll(frags, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(cat, "array set DEV_PATHS {HM-A {{50 /config/img/devices/50/a.png}}}\n")
	write(filepath.Join(frags, "hb.devdb.tcl"), "array set DEV_PATHS {\n{HB-X} {{50 /config/img/devices/50/hb-x.png} {250 /config/img/devices/250/hb-x.png}}\n{HM-A} {{50 /config/img/devices/50/evil.png}}\n}\n")
	write(filepath.Join(frags, "ignored.txt"), "array set DEV_PATHS {HB-Y {{50 /config/img/devices/50/y.png}}}")
	c := &Catalog{Path: cat, FragmentDir: frags}
	if c.Image("HB-X") != "/config/img/devices/50/hb-x.png" || c.Image("hb-x") == "" || c.Image("HM-A") != "/config/img/devices/50/a.png" || c.Image("HB-Y") != "" {
		t.Fatalf("%q %q %q", c.Image("HB-X"), c.Image("HM-A"), c.Image("HB-Y"))
	}
	write(filepath.Join(frags, "tm.devdb.tcl"), "array set DEV_PATHS {{HB-Z} {{50 /config/img/devices/50/z.png}} {HB-X} {{50 /config/img/devices/50/other.png}}}\n")
	if c.Image("HB-Z") != "/config/img/devices/50/z.png" || c.Image("HB-X") != "/config/img/devices/50/hb-x.png" {
		t.Fatal("a new fragment was not read, or replaced an earlier one's type")
	}
	if err := os.Remove(cat); err != nil {
		t.Fatal(err)
	}
	if c.Image("HB-Z") == "" {
		t.Fatal("fragments without the catalogue")
	}
	none := &Catalog{Path: filepath.Join(dir, "none"), FragmentDir: "-"}
	if none.Image("HB-Z") != "" {
		t.Fatal("no files")
	}
}
