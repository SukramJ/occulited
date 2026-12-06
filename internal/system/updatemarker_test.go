package system

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

func sumOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// matched is the download's answer for a file whose bytes hashed to the published checksum.
func matched(body []byte) func() (string, error) {
	return func() (string, error) { return sumOf(body), nil }
}

// occulited task 223: a download is held against its published checksum when its last byte is
// written; one that matched is checked in full all the same - its image inflated and hashed against
// the checksum the archive carries for it - before anything reboots.
func TestCheckOfADownload(t *testing.T) {
	old := updateFree
	updateFree = func(string) (int64, error) { return 1 << 40, nil }
	t.Cleanup(func() { updateFree = old })
	ctx := context.Background()
	const file = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip"
	const member = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.img"
	img := releaseImage(t, "fat16")
	good := releaseZip(t, img, nil)
	// an archive whose image is not what its checksum says: its published checksum may well match
	unhashed := releaseZip(t, img, func(m map[string][]byte) {
		m[member+".sha256"] = []byte(strings.Repeat("0", 64) + "  " + member + "\n")
	})

	t.Run("a matching download: checked in full, the image's version known", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		var last, total int64
		u, err := r.StageSystemUpdateWatched(ctx, file, 0, bytes.NewReader(good), func(done, of int64) { last, total = done, of }, matched(good))
		if err != nil {
			t.Fatal(err)
		}
		if !u.Checked || u.Image == nil || u.Image.Lite != "2.1.0-rc.1" || u.Image.Platform != "rpi3" {
			t.Errorf("%+v image %+v", u, u.Image)
		}
		// the members unpacked, the archive not read a second time for its checksum
		if last != total || total <= int64(len(img)) || total >= int64(len(img)+len(good)) {
			t.Errorf("progress ended at %d of %d (image %d, file %d)", last, total, len(img), len(good))
		}
	})
	t.Run("the image is inflated and hashed although the published checksum matched", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		_, err := r.StageSystemUpdateWatched(ctx, file, 0, bytes.NewReader(unhashed), nil, matched(unhashed))
		checkCode(t, err, UpdateChecksum)
		if r.StagedSystemUpdate() != nil {
			t.Error("staged anyway")
		}
		if left, _ := os.ReadDir(r.join("/usr/local/tmp")); len(left) != 0 {
			t.Errorf("the refused file stayed: %v", left)
		}
	})
	t.Run("another board's image is refused", func(t *testing.T) {
		r := systemWith(t, "rpi4", 16)
		_, err := r.StageSystemUpdateWatched(ctx, file, 0, bytes.NewReader(good), nil, matched(good))
		if ce := checkCode(t, err, UpdatePlatform); ce.Detail["image"] != "rpi3" || ce.Detail["system"] != "rpi4" {
			t.Errorf("detail %v", ce.Detail)
		}
	})
	t.Run("a download that does not match is dropped before it is read again", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		mismatch := errors.New("sha256 mismatch")
		checks := 0
		_, err := r.StageSystemUpdateWatched(ctx, file, 0, bytes.NewReader(good), func(int64, int64) { checks++ }, func() (string, error) { return "", mismatch })
		if !errors.Is(err, mismatch) || checks != 0 {
			t.Fatalf("err %v, %d progress calls", err, checks)
		}
		if r.StagedSystemUpdate() != nil {
			t.Error("staged anyway")
		}
		if left, _ := os.ReadDir(r.join(StagingDir)); len(left) != 0 {
			t.Errorf("the file stayed in the staging directory: %v", left)
		}
	})
	t.Run("a release that publishes no checksum: the archive hashed after its members", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		var total int64
		if _, err := r.StageSystemUpdateWatched(ctx, file, 0, bytes.NewReader(good), func(_, of int64) { total = of }, func() (string, error) { return "", nil }); err != nil {
			t.Fatal(err)
		}
		if total < int64(len(img)+len(good)) {
			t.Errorf("progress total %d: the archive's own read is not counted", total)
		}
		_, err := r.StageSystemUpdateWatched(ctx, file, 0, bytes.NewReader(unhashed), nil, func() (string, error) { return "", nil })
		checkCode(t, err, UpdateChecksum)
	})
	t.Run("a cancelled request ends the archive's read", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := hashFile(cctx, writeTemp(t, file, good), nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	})
}

// What was checked is left for the recovery when the update is armed: the file, its sha256, the
// image's name and the checksum the archive carries for it - and goes with the update.
func TestUpdateMarker(t *testing.T) {
	old := updateFree
	updateFree = func(string) (int64, error) { return 1 << 40, nil }
	t.Cleanup(func() { updateFree = old })
	ctx := context.Background()
	const file = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip"
	const member = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.img"
	img := releaseImage(t, "fat16")
	good := releaseZip(t, img, nil)
	read := func(t *testing.T, r Root) map[string]string {
		t.Helper()
		b, err := os.ReadFile(r.join(updateMarker))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			k, v, ok := strings.Cut(line, "=")
			// the recovery reads the values with a pattern of plain characters
			if !ok || !streamPathRe.MatchString(v) {
				t.Errorf("line %q", line)
			}
			out[k] = v
		}
		return out
	}
	// the archive's checksum: the published one a download matched, or the file hashed
	for _, source := range []string{"download", "upload"} {
		t.Run("after the check of the "+source, func(t *testing.T) {
			r := systemWith(t, "rpi3", 16)
			var published func() (string, error)
			if source == "download" {
				published = matched(good)
			}
			if _, err := r.StageSystemUpdateWatched(ctx, file, 0, bytes.NewReader(good), nil, published); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(r.join(updateMarker)); !os.IsNotExist(err) {
				t.Error("a marker before the update is armed")
			}
			if err := r.ArmSystemUpdate(ctx); err != nil {
				t.Fatal(err)
			}
			st, err := os.Stat(r.join(updateDir + "/" + file))
			if err != nil {
				t.Fatal(err)
			}
			m := read(t, r)
			want := map[string]string{
				"CHECK_FORMAT": "1", "CHECK_ARCHIVE": "/usr/local/tmp/" + file, "CHECK_SHA256": sumOf(good),
				"CHECK_MEMBER": member, "CHECK_MEMBER_SHA256": sumOf(img),
			}
			for k, v := range want {
				if m[k] != v {
					t.Errorf("%s=%q, want %q", k, m[k], v)
				}
			}
			if m["CHECK_SIZE"] != strconv.FormatInt(st.Size(), 10) || m["CHECK_MTIME"] != strconv.FormatInt(st.ModTime().Unix(), 10) || len(m) != len(want)+2 {
				t.Errorf("marker %v", m)
			}
			r.DiscardSystemUpdate()
			if _, err := os.Lstat(r.join(updateMarker)); !os.IsNotExist(err) {
				t.Error("the marker outlived the update")
			}
		})
	}
	t.Run("a file the recovery does not install from the archive leaves none, and takes an older one away", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		if _, err := r.StageSystemUpdate(ctx, "odd.zip", 0, bytes.NewReader(releaseZip(t, img, func(m map[string][]byte) { m[member+".sha256"] = nil }))); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.join(updateMarker), []byte("CHECK_FORMAT=1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := r.ArmSystemUpdate(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(r.join(updateMarker)); !os.IsNotExist(err) {
			t.Error("a marker for a file the recovery unpacks")
		}
	})
	t.Run("a new staging takes the last update's marker away", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		if _, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good)); err != nil {
			t.Fatal(err)
		}
		if err := r.ArmSystemUpdate(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good)); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(r.join(updateMarker)); !os.IsNotExist(err) {
			t.Error("the marker of the update before stayed")
		}
	})
	t.Run("nothing is written for a check without an archive checksum or with odd names", func(t *testing.T) {
		st, err := os.Stat(writeTemp(t, "u.zip", good))
		if err != nil {
			t.Fatal(err)
		}
		l := &streamLayout{Member: member, SHA256: sumOf(img)}
		for name, c := range map[string]struct {
			path  string
			check *updateCheck
		}{
			"no check":      {"/usr/local/tmp/u.zip", nil},
			"no layout":     {"/usr/local/tmp/u.zip", &updateCheck{ArchiveSHA256: sumOf(good)}},
			"no checksum":   {"/usr/local/tmp/u.zip", &updateCheck{Stream: l}},
			"an odd path":   {"/usr/local/tmp/u $(x).zip", &updateCheck{ArchiveSHA256: sumOf(good), Stream: l}},
			"an odd member": {"/usr/local/tmp/u.zip", &updateCheck{ArchiveSHA256: sumOf(good), Stream: &streamLayout{Member: "a b.img", SHA256: sumOf(img)}}},
			"a bad sum":     {"/usr/local/tmp/u.zip", &updateCheck{ArchiveSHA256: sumOf(good), Stream: &streamLayout{Member: member, SHA256: "xyz"}}},
		} {
			if got := markerText(c.path, st, c.check); got != "" {
				t.Errorf("%s: %q", name, got)
			}
		}
	})
}

// occulited task 228: at start, a marker without a staged update goes; one beside a staged update
// (even one whose file is gone) stays.
func TestDropStaleUpdateMarker(t *testing.T) {
	cases := []struct {
		name          string
		marker, link  bool
		dangling      bool
		want, removed bool
	}{
		{"nothing there", false, false, false, false, false},
		{"marker, no update", true, false, false, true, true},
		{"marker beside a staged update", true, true, false, false, false},
		{"marker beside a link whose file is gone", true, true, true, false, false},
		{"update without marker", false, true, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := systemWith(t, "rpi3", 16)
			if c.marker {
				if err := os.WriteFile(r.join(updateMarker), []byte("CHECK_FORMAT=1\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.link {
				target := "tmp/update.zip"
				if !c.dangling {
					if err := os.MkdirAll(r.join("/usr/local/tmp"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(r.join("/usr/local/tmp/update.zip"), []byte("x"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, r.join(updateLink)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.DropStaleUpdateMarker()
			if err != nil || got != c.want {
				t.Fatalf("dropped %v, %v; want %v", got, err, c.want)
			}
			_, statErr := os.Lstat(r.join(updateMarker))
			if gone := os.IsNotExist(statErr); c.marker && gone != c.removed {
				t.Errorf("marker gone %v, want %v", gone, c.removed)
			}
		})
	}
}
