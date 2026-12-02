package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rebootCounter is an addon manager whose Reboot only counts.
type rebootCounter struct {
	scriptBox
	reboots int
}

func (m *rebootCounter) Reboot(context.Context) error { m.reboots++; return nil }

// zipOf is a firmware zip of the members given, in this order; the EULAs are added.
func zipOf(t *testing.T, names []string, m map[string][]byte) []byte {
	t.Helper()
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for _, n := range append(names, "EULA.en", "EULA.de") {
		f, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		body, ok := m[n]
		if !ok {
			body = []byte(n)
		}
		_, _ = f.Write(body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return zb.Bytes()
}

func uploadUpdate(t *testing.T, srv *httptest.Server, name string, body []byte) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+"/api/system/v1/system-update/upload?name="+name, bytes.NewReader(body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// openccu-lite task 531: what the recovery would refuse is refused by the API before anything
// reboots - at the upload, and at the install for a file that is not the one that was checked -
// with the check's code and detail; GET /system-update says that a staged file was checked and
// what installing it means.
func TestSystemUpdateIsCheckedBeforeTheReboot(t *testing.T) {
	r := fakeRoot(t)
	_ = os.MkdirAll(filepath.Join(string(r), "usr/local/tmp"), 0o755)
	_ = os.WriteFile(filepath.Join(string(r), "VERSION"), []byte("VERSION=3.89.14\nPRODUCT=ova\nPLATFORM=ova\nVARIANT=lite\nLITE=2.1.0\n"), 0o644)
	api := &SystemAPI{Root: r}
	box := &rebootCounter{}
	api.Manager = box
	mux := http.NewServeMux()
	api.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	marker := filepath.Join(string(r), "usr/local/.recoveryMode")
	nothingHappened := func(what string) {
		t.Helper()
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("%s: the recovery marker is set", what)
		}
		if box.reboots != 0 {
			t.Errorf("%s: %d reboots", what, box.reboots)
		}
		if b := api.upd.view(); b != nil {
			t.Errorf("%s: the update slot is kept: %+v", what, b)
		}
	}

	img := bytes.Repeat([]byte("image"), 2000)
	sum := sha256.Sum256(img)
	const imgName = "openccu-lite-x86_64-ova-2.0.0.img"
	good := zipOf(t, []string{imgName, imgName + ".sha256"}, map[string][]byte{imgName: img, imgName + ".sha256": []byte(hex.EncodeToString(sum[:]) + "  " + imgName + "\n")})

	// an image that does not match the checksum beside it: refused, nothing staged
	bad := zipOf(t, []string{imgName, imgName + ".sha256"}, map[string][]byte{imgName: img, imgName + ".sha256": []byte(strings.Repeat("0", 64) + "  " + imgName + "\n")})
	st, out := uploadUpdate(t, srv, "openccu-lite-x86_64-ova-2.0.0.zip", bad)
	if st != 422 || out["error"] != "update-checksum" || out["detail"].(map[string]any)["member"] != imgName {
		t.Fatalf("a wrong checksum: %d %v", st, out)
	}
	if st, out, _ := do(t, srv, "GET", "/api/system/v1/system-update", "", nil); st != 200 || out["staged"] != nil {
		t.Fatalf("staged after the refusal: %v", out["staged"])
	}
	// an archive cut short
	if st, out := uploadUpdate(t, srv, "openccu-lite-x86_64-ova-2.0.0.zip", good[:len(good)-40]); st != 422 {
		t.Fatalf("a cut archive: %d %v", st, out)
	}
	nothingHappened("refused uploads")

	// the good one: staged, checked, and an older version than the one that runs
	st, out = uploadUpdate(t, srv, "openccu-lite-x86_64-ova-2.0.0.zip", good)
	if st != 200 || out["checked"] != true {
		t.Fatalf("upload: %d %v", st, out)
	}
	_, out, _ = do(t, srv, "GET", "/api/system/v1/system-update", "", nil)
	staged, _ := out["staged"].(map[string]any)
	if staged == nil || staged["checked"] != true || staged["direction"] != "downgrade" {
		t.Fatalf("staged: %v", staged)
	}

	// the file changes after its check (a card that reads wrong, another hand): the install reads it
	// again, refuses, and nothing reboots
	path := filepath.Join(string(r), "usr/local/tmp/openccu-lite-x86_64-ova-2.0.0.zip")
	changed := bytes.Clone(good)
	changed[len(changed)/3] ^= 0xFF
	if err := os.WriteFile(path, changed, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(path, time.Now().Add(time.Minute), time.Now().Add(time.Minute))
	_, out, _ = do(t, srv, "GET", "/api/system/v1/system-update", "", nil)
	if staged, _ := out["staged"].(map[string]any); staged == nil || staged["checked"] != false {
		t.Errorf("a changed file still reported as checked: %v", staged)
	}
	st, out, _ = do(t, srv, "POST", "/api/system/v1/system-update/install", "{}", nil)
	if st != 422 || (out["error"] != "update-damaged" && out["error"] != "update-checksum") {
		t.Fatalf("install of a changed file: %d %v", st, out)
	}
	nothingHappened("the refused install")

	// the file gone: update-missing
	_ = os.Remove(path)
	if st, out, _ := do(t, srv, "POST", "/api/system/v1/system-update/install", "{}", nil); st != 422 || out["error"] != "update-missing" {
		t.Fatalf("install of a missing file: %d %v", st, out)
	}
	nothingHappened("the missing file")

	// and the good file again installs: the same version as the running one is named as such
	_ = os.WriteFile(filepath.Join(string(r), "VERSION"), []byte("VERSION=3.89.14\nPRODUCT=ova\nPLATFORM=ova\nVARIANT=lite\nLITE=2.0.0\n"), 0o644)
	if st, out := uploadUpdate(t, srv, "openccu-lite-x86_64-ova-2.0.0.zip", good); st != 200 {
		t.Fatalf("upload: %d %v", st, out)
	}
	_, out, _ = do(t, srv, "GET", "/api/system/v1/system-update", "", nil)
	if staged, _ := out["staged"].(map[string]any); staged == nil || staged["direction"] != "same" {
		t.Errorf("direction: %v", out["staged"])
	}
	if st, out, _ := do(t, srv, "POST", "/api/system/v1/system-update/install", "{}", nil); st != 200 || out["rebooting"] != true {
		t.Fatalf("install: %d %v", st, out)
	}
	if _, err := os.Stat(marker); err != nil || box.reboots != 1 {
		t.Errorf("not armed and rebooted once: %v, %d reboots", err, box.reboots)
	}
}
