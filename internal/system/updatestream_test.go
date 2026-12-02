package system

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures both implementations of the decision read (testdata/updatestream/make.sh): what
// verdicts.txt says about each zip is what zipStream must say - and what the recovery's
// zip_stream_probe says, checked by the fork's lite-fwinstall-stream-test.sh on the same files.
func TestZipStreamFixtures(t *testing.T) {
	dir := filepath.Join("testdata", "updatestream")
	verdicts, err := os.ReadFile(filepath.Join(dir, "verdicts.txt"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	yes := 0
	for _, line := range strings.Split(strings.TrimSpace(string(verdicts)), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			t.Fatalf("verdicts.txt: %q", line)
		}
		seen[f[0]] = true
		got := "no"
		if l := zipStream(filepath.Join(dir, f[0]), "/usr/local/tmp/"+f[0]); l != nil {
			got = fmt.Sprintf("yes %s %d %d %d %d", l.Member, l.BootStart, l.BootSize, l.RootStart, l.RootSize)
			yes++
			if len(l.SHA256) != 64 || l.Size <= 0 {
				t.Errorf("%s: sha256 %q, size %d", f[0], l.SHA256, l.Size)
			}
		}
		if want := strings.Join(f[1:], " "); got != want {
			t.Errorf("%s: %s, verdicts.txt says %s", f[0], got, want)
		}
	}
	// every zip has a verdict, and the set says yes and no often enough to mean something
	zips, _ := filepath.Glob(filepath.Join(dir, "*.zip"))
	for _, z := range zips {
		if !seen[filepath.Base(z)] {
			t.Errorf("%s has no line in verdicts.txt", filepath.Base(z))
		}
	}
	if len(zips) != len(seen) || yes < 5 || len(seen)-yes < 10 {
		t.Errorf("%d zips, %d verdicts, %d yes", len(zips), len(seen), yes)
	}
}

// streamZip is a zip of the release's shape around an image of the given partitions (bytes): the
// image with a real partition table, its sha256 file, the EULAs the staging check asks for.
func streamZip(t *testing.T, bootStart, bootSize, rootStart, rootSize int64) []byte {
	t.Helper()
	img := make([]byte, rootStart+rootSize)
	put := func(n int, typ byte, start, size int64) {
		e := img[446+16*n:]
		e[4] = typ
		binary.LittleEndian.PutUint32(e[8:], uint32(start/512))
		binary.LittleEndian.PutUint32(e[12:], uint32(size/512))
	}
	put(0, 0x0c, bootStart, bootSize)
	put(1, 0x83, rootStart, rootSize)
	img[510], img[511] = 0x55, 0xAA
	sum := sha256.Sum256(img)
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, body := range map[string][]byte{
		"openccu-lite-x86_64-ova-1.0.0.img":        img,
		"openccu-lite-x86_64-ova-1.0.0.img.sha256": []byte(hex.EncodeToString(sum[:]) + "  openccu-lite-x86_64-ova-1.0.0.img\n"),
		"EULA.en": []byte("en"), "EULA.de": []byte("de"), "LICENSE": []byte("l"),
	} {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// What zipStream's path rule is about: the recovery writes the archive's path into a description
// it reads back with plain characters only, so a path with anything else is unpacked there.
func TestZipStreamPath(t *testing.T) {
	p := filepath.Join(t.TempDir(), "u.zip")
	if err := os.WriteFile(p, streamZip(t, 512, 1<<20, 512+1<<20, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if zipStream(p, "/usr/local/tmp/openccu-lite-x86_64-ova-1.0.0.zip") == nil {
		t.Error("a plain path is refused")
	}
	for _, bad := range []string{"/usr/local/tmp/with space.zip", "/usr/local/tmp/ü.zip", "/usr/local/tmp/a$b.zip", ""} {
		if zipStream(p, bad) != nil {
			t.Errorf("%q taken", bad)
		}
	}
	if zipStream(filepath.Join(t.TempDir(), "missing.zip"), "/usr/local/tmp/missing.zip") != nil {
		t.Error("a missing file taken")
	}
}

// openccu-lite task 530: a release zip is installed from the archive, so the recovery needs the
// image's head and boot partition beside it, not the unpacked image. The staging check and the
// check before the reboot ask for that; a zip of another shape still needs its unpacked size.
func TestUpdateSpaceStreamed(t *testing.T) {
	var free int64
	old := updateFree
	updateFree = func(string) (int64, error) { return free, nil }
	t.Cleanup(func() { updateFree = old })
	const boot, root = 2 << 20, 6 << 20
	body := streamZip(t, 512, boot, 512+boot, root)
	keep := int64(512 + boot)
	unpacked := int64(512 + boot + root)

	r := rootWith(t, map[string]string{"usr/local/.keep": ""})
	// room for what is kept, not for the image: staged
	free = keep + updateSpaceMargin + 1
	u, err := r.StageSystemUpdate(context.Background(), "openccu-lite-x86_64-ova-1.0.0.zip", 0, bytes.NewReader(body))
	if err != nil || u == nil || u.Kind != "zip" {
		t.Fatalf("a streamed zip with room for its boot partition is refused: %v", err)
	}
	if free >= unpacked+updateSpaceMargin {
		t.Fatal("the test's free space would fit the unpacked image too")
	}
	// the recovery's rule: not below the free space
	free = keep + updateSpaceMargin
	var se *UpdateSpaceError
	if err := r.ArmSystemUpdate(context.Background()); !errors.As(err, &se) || se.Required != keep+updateSpaceMargin || se.Free != free {
		t.Fatalf("armed without the room for the boot partition: %v", err)
	}
	if !strings.Contains(se.Error(), "needed to install it") {
		t.Errorf("text: %v", se)
	}

	// the same image without its checksum file is unpacked by the recovery: the unpacked size
	zr, _ := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range zr.File {
		if strings.HasSuffix(e.Name, ".sha256") {
			continue
		}
		if err := w.Copy(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = w.Close()
	free = keep + updateSpaceMargin + 1
	_, err = r.StageSystemUpdate(context.Background(), "openccu-lite-x86_64-ova-1.0.0.zip", 0, bytes.NewReader(b.Bytes()))
	if !errors.As(err, &se) || se.Required < unpacked+updateSpaceMargin {
		t.Fatalf("a zip the recovery unpacks was staged without the room: %v", err)
	}
}
