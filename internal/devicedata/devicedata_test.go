package devicedata

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hobbyquaker/occulited/internal/devimg"
)

// desc is a minimal device description of the shape rfd's files have.
func desc(typ, model string) string {
	return `<?xml version="1.0" encoding="iso-8859-1"?>
<device version="2">
  <supported_types>
    <type name="` + typ + `" id="` + typ + `">
      <parameter index="10.0" size="2.0" const_value="` + model + `" />
      <parameter index="9.0" size="1.0" cond_op="GE" const_value="0x10" />
    </type>
  </supported_types>
  <paramset type="MASTER" id="m"><parameter id="X"><logical type="integer"/></parameter></paramset>
</device>
`
}

const png1 = "\x89PNG\r\n\x1a\n0000"

const devdb = `# a fragment of DEVDB.tcl's shape
array set DEV_PATHS {
{HB-UNI-Sen-DIST-US} {{50 /config/img/devices/50/hb-uni-sen-dist-us_thumb.png} {250 /config/img/devices/250/hb-uni-sen-dist-us.png}}
HB-B {{250 /config/img/devices/250/hb-b.png}}
}
array set DEV_DESCRIPTION {HB-B {not the system's}}
`

// staged writes a staging directory (or any tree) and opens it as an os.Root.
func staged(t *testing.T, files map[string]string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		switch {
		case strings.HasPrefix(content, "->"):
			if err := os.Symlink(strings.TrimPrefix(content, "->"), p); err != nil {
				t.Fatal(err)
			}
		case content == "/":
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestLoadGood(t *testing.T) {
	r := staged(t, map[string]string{
		"rftypes/hb-uni-sen-dist-us.xml":        desc("HB-UNI-Sen-DIST-US", "0xF9D6"),
		"rftypes/hb-uni-sen-dist-us_e_v1_1.xml": desc("HB-UNI-Sen-DIST-US", "0xf9d6"),
		"img/50/hb-uni-sen-dist-us_thumb.png":   png1,
		"img/250/hb-uni-sen-dist-us.png":        png1,
		"devdb.tcl":                             devdb,
	})
	s, err := Load(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Descriptions) != 2 || len(s.Pictures) != 2 || len(s.Entries) != 2 || s.Empty() {
		t.Fatalf("set %+v", s)
	}
	if d := s.Descriptions[0]; d.Types[0] != "HB-UNI-Sen-DIST-US" || d.Models[0] != "0xf9d6" || len(d.Models) != 1 {
		t.Fatalf("description %+v", d)
	}
	if e := s.Entries[1]; e.Type != "HB-UNI-Sen-DIST-US" || e.Paths["50"] != "/config/img/devices/50/hb-uni-sen-dist-us_thumb.png" || len(e.Paths) != 2 {
		t.Fatalf("entry %+v", e)
	}
	// the same ids in two descriptions of one set (firmware variants) are no conflict, and an index
	// without them none either
	if err := s.Conflicts(Index{Types: map[string]string{"HM-X": "a.xml"}, Models: map[string]string{"0x0001": "a.xml"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Conflicts(Index{Types: map[string]string{"HB-UNI-Sen-DIST-US": "x.xml"}}); err == nil || !strings.Contains(err.Error(), "x.xml") {
		t.Fatalf("type conflict: %v", err)
	}
	if err := s.Conflicts(Index{Types: map[string]string{}, Models: map[string]string{"0xf9d6": "rf_s.xml"}}); err == nil || !strings.Contains(err.Error(), "model id") {
		t.Fatalf("model conflict: %v", err)
	}
	// nothing staged is an empty set; one picture size alone is fine
	if s, err := Load(staged(t, map[string]string{"x": "y"})); err != nil || !s.Empty() {
		t.Fatalf("empty: %v %+v", err, s)
	}
	s2, err := Load(staged(t, map[string]string{"img/250/a.png": png1}))
	if err != nil || len(s2.Pictures) != 1 || s2.Pictures[0].Size != "250" {
		t.Fatalf("one size: %v %+v", err, s2)
	}
	if !(*Set)(nil).Empty() {
		t.Fatal("nil set")
	}
}

func TestLoadRefuses(t *testing.T) {
	big := strings.Repeat("x", MaxPictureBytes)
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"rftypes not a dir", map[string]string{"rftypes": "y"}, "not a directory"},
		{"rftypes a link", map[string]string{"real/a.xml": desc("A", "0x1"), "rftypes": "->real"}, "not a directory"},
		{"file link", map[string]string{"rftypes/a.xml": "->../b.xml", "b.xml": desc("A", "0x1")}, "not a regular file"},
		{"bad name", map[string]string{"rftypes/a b.xml": desc("A", "0x1")}, "file name"},
		{"wrong suffix", map[string]string{"rftypes/a.txt": "x"}, "file name"},
		{"subdir", map[string]string{"rftypes/sub.xml/": "/"}, "not a regular file"},
		{"broken xml", map[string]string{"rftypes/a.xml": "<device><supported_types>"}, "well-formed"},
		{"wrong root", map[string]string{"rftypes/a.xml": "<html/>"}, "not a device description"},
		{"no types", map[string]string{"rftypes/a.xml": "<device><supported_types/></device>"}, "no supported type"},
		{"type without id", map[string]string{"rftypes/a.xml": `<device><supported_types><type name="x"/></supported_types></device>`}, "without an id"},
		{"empty", map[string]string{"rftypes/a.xml": ""}, "no XML element"},
		{"two roots", map[string]string{"rftypes/a.xml": desc("A", "0x1") + "<device/>"}, "more than one root"},
		{"encoding", map[string]string{"rftypes/a.xml": `<?xml version="1.0" encoding="koi8-r"?><device/>`}, "well-formed"},
		{"not png", map[string]string{"img/50/a.png": "GIF89a"}, "not a PNG"},
		{"png too large", map[string]string{"img/50/a.png": png1 + big}, "larger than"},
		{"images size not dir", map[string]string{"img/50": "x"}, "not a directory"},
		{"devdb a link", map[string]string{"x.tcl": devdb, "devdb.tcl": "->x.tcl"}, "not a regular file"},
		{"devdb too large", map[string]string{"devdb.tcl": devdb + strings.Repeat(" ", MaxDevDBBytes)}, "larger than"},
		{"devdb empty", map[string]string{"devdb.tcl": "set DEV_LIST {}"}, "no DEV_PATHS"},
		{"devdb bad type", map[string]string{"devdb.tcl": "array set DEV_PATHS {{a$b} {{50 /config/img/devices/50/a.png}}}"}, "shape"},
		{"devdb size mismatch", map[string]string{"devdb.tcl": "array set DEV_PATHS {A {{50 /config/img/devices/250/a.png}}}"}, "/config/img/devices/50"},
		{"devdb other size", map[string]string{"devdb.tcl": "array set DEV_PATHS {A {{100 /config/img/devices/100/a.png}}}"}, "size 100"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Load(staged(t, c.files))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestLoadLimits(t *testing.T) {
	files := map[string]string{}
	for i := 0; i <= MaxFiles; i++ {
		files[filepath.Join("img", "50", "p"+strconv.Itoa(i)+".png")] = png1
	}
	if _, err := Load(staged(t, files)); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("files: %v", err)
	}
	big := strings.Repeat("y", MaxPictureBytes-len(png1))
	files = map[string]string{}
	for i := 0; i < MaxTotalBytes/MaxPictureBytes+1; i++ {
		files[filepath.Join("img", "250", "p"+strconv.Itoa(i)+".png")] = png1 + big
	}
	if _, err := Load(staged(t, files)); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("bytes: %v", err)
	}
}

type entry struct {
	name, body string
	flag       byte
}

// archive writes a package archive, gzipped when gz.
func archive(t *testing.T, gz bool, entries ...entry) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.flag}
		switch e.flag {
		case tar.TypeDir:
			h.Mode = 0o755
		case tar.TypeSymlink:
			h.Linkname = e.body
		default:
			h.Typeflag = tar.TypeReg
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	if gz {
		var z bytes.Buffer
		w := gzip.NewWriter(&z)
		_, _ = w.Write(b)
		_ = w.Close()
		b = z.Bytes()
	}
	p := filepath.Join(t.TempDir(), "addon.tar.gz")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

var homebrew = Spec{RFTypes: "homebrew/rftypes", Images: "homebrew/img/devices", DevDB: "homebrew/devdb.tcl"}

func TestExtractArchive(t *testing.T) {
	a := archive(t, true,
		entry{"./openccu-lite.json", "{}", 0},
		entry{"./homebrew/", "", tar.TypeDir},
		entry{"./homebrew/rftypes/", "", tar.TypeDir},
		entry{"./homebrew/rftypes/hb-a.xml", desc("HB-A", "0xF001"), 0},
		entry{"./homebrew/rftypes/hb-b.xml", desc("HB-B", "0xF002"), 0},
		entry{"./homebrew/img/devices/50/hb-a_thumb.png", png1, 0},
		entry{"./homebrew/img/devices/250/hb-a.png", png1, 0},
		entry{"./homebrew/img/devices/README.md", "not taken", 0},
		entry{"./homebrew/devdb.tcl", devdb, 0},
		entry{"./update_script", "#!/bin/sh\n", 0},
	)
	dst := t.TempDir()
	n, err := ExtractArchive(a, homebrew, dst)
	if err != nil || n != 5 {
		t.Fatalf("%d %v", n, err)
	}
	r, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	s, err := Load(r)
	if err != nil || len(s.Descriptions) != 2 || len(s.Pictures) != 2 || len(s.Entries) != 2 {
		t.Fatalf("%v %+v", err, s)
	}
	// a plain tar without directory entries, and a block of rftypes alone
	b := archive(t, false, entry{"homebrew/rftypes/hb-a.xml", desc("HB-A", "0xF001"), 0})
	if n, err := ExtractArchive(b, Spec{RFTypes: "homebrew/rftypes"}, t.TempDir()); err != nil || n != 1 {
		t.Fatalf("plain: %d %v", n, err)
	}
}

func TestExtractArchiveRefuses(t *testing.T) {
	x := desc("HB-A", "0xF001")
	cases := []struct {
		name    string
		spec    Spec
		entries []entry
		want    string
	}{
		{"rftypes missing", homebrew, []entry{{"homebrew/img/devices/50/a.png", png1, 0}, {"homebrew/devdb.tcl", devdb, 0}}, "devices.rftypes"},
		{"images missing", Spec{Images: "img"}, []entry{{"img/README", "x", 0}}, "neither 50/ nor 250/"},
		{"devdb missing", Spec{DevDB: "d.tcl"}, []entry{{"x", "y", 0}}, "devices.devdb"},
		{"devdb a link", Spec{DevDB: "d.tcl"}, []entry{{"d.tcl", "/etc/passwd", tar.TypeSymlink}}, "not a regular file"},
		{"rftypes a file", Spec{RFTypes: "r"}, []entry{{"r", "x", 0}}, "not a directory"},
		{"a link in rftypes", Spec{RFTypes: "r"}, []entry{{"r/a.xml", "/etc/shadow", tar.TypeSymlink}}, "not a regular file"},
		{"a directory in rftypes", Spec{RFTypes: "r"}, []entry{{"r/sub/", "", tar.TypeDir}}, "only files"},
		{"a bad name", Spec{RFTypes: "r"}, []entry{{"r/a b.xml", x, 0}}, "file name"},
		{"too large", Spec{Images: "i"}, []entry{{"i/50/a.png", png1 + strings.Repeat("x", MaxPictureBytes), 0}}, "larger than"},
		{"not inside", Spec{RFTypes: "../r"}, nil, "not a path inside"},
		{"twice", Spec{RFTypes: "r"}, []entry{{"r/a.xml", x, 0}, {"r/a.xml", x, 0}}, "exists"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ExtractArchive(archive(t, true, c.entries...), c.spec, t.TempDir())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
	if _, err := ExtractArchive(filepath.Join(t.TempDir(), "none"), homebrew, t.TempDir()); err == nil {
		t.Fatal("no archive")
	}
	bad := filepath.Join(t.TempDir(), "bad.tgz")
	_ = os.WriteFile(bad, []byte{0x1f, 0x8b, 0, 0}, 0o644)
	if _, err := ExtractArchive(bad, homebrew, t.TempDir()); err == nil {
		t.Fatal("broken gzip")
	}
	if cleanRel("a/../b") != "" || cleanRel("/a") != "" || cleanRel("a/") != "a" || cleanRel(".") != "" {
		t.Fatal("cleanRel")
	}
}

func TestParseDescriptionEncodings(t *testing.T) {
	latin := "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><device><supported_types><type id=\"T\xe4\"/></supported_types></device>"
	types, _, err := ParseDescription("a.xml", []byte(latin))
	if err != nil || types[0] != "Tä" {
		t.Fatalf("latin1: %v %v", types, err)
	}
	utf := `<?xml version="1.0" encoding="UTF-8"?><device><supported_types><type id="U"/><type id="U"/></supported_types></device>`
	types, models, err := ParseDescription("b.xml", []byte(utf))
	if err != nil || len(types) != 1 || len(models) != 0 {
		t.Fatalf("utf8: %v %v %v", types, models, err)
	}
	// a parameter at index 10.0 outside a supported type is not a model id
	other := `<device><supported_types><type id="V"/></supported_types><frames><frame><parameter index="10.0" size="2.0" const_value="0x9"/></frame></frames></device>`
	if _, models, err := ParseDescription("c.xml", []byte(other)); err != nil || len(models) != 0 {
		t.Fatalf("frame parameter: %v %v", models, err)
	}
}

func TestIndexDir(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("rf_s.xml", desc("HM-Sec-SC", "0x002F"))
	write("rf_s2.xml", desc("HM-Sec-SC", "0x002f"))
	write("own.xml", desc("OWN", "0xF000"))
	write("broken.xml", "<device>")
	write("notes.txt", "x")
	if err := os.Mkdir(filepath.Join(dir, "replaceMap"), 0o755); err != nil {
		t.Fatal(err)
	}
	idx := IndexDir(dir, func(n string) bool { return n == "own.xml" })
	if idx.Types["HM-Sec-SC"] != "rf_s.xml" || idx.Models["0x002f"] != "rf_s.xml" || idx.Types["OWN"] != "" || len(idx.Types) != 1 {
		t.Fatalf("index %+v", idx)
	}
	if idx := IndexDir(filepath.Join(dir, "none"), nil); len(idx.Types) != 0 {
		t.Fatal("missing dir")
	}
}

func TestRenderDevDBParsesBack(t *testing.T) {
	b := RenderDevDB([]Entry{
		{Type: "HB-B", Paths: map[string]string{"250": "/config/img/devices/250/b.png"}},
		{Type: "HB A", Paths: map[string]string{"50": "/config/img/devices/50/a_thumb.png", "250": "/config/img/devices/250/a.png"}},
	})
	got := devimg.Parse(string(b))
	if got["HB A"] != "/config/img/devices/50/a_thumb.png" || len(got) != 1 {
		t.Fatalf("parsed back %v from\n%s", got, b)
	}
	if !strings.Contains(string(b), "{HB-B} {{250 /config/img/devices/250/b.png}}") {
		t.Fatalf("text\n%s", b)
	}
	if e, err := ParseDevDB(b); err != nil || len(e) != 2 {
		t.Fatalf("round trip: %v %+v", err, e)
	}
	if s, n, ok := PictureName("/config/img/devices/250/b.png"); !ok || s != "250" || n != "b.png" {
		t.Fatal("PictureName")
	}
	if _, _, ok := PictureName("/config/img/devices/250/../b.png"); ok {
		t.Fatal("PictureName ..")
	}
}
