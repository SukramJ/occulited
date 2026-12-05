package system

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fatFixture is a boot partition from testdata/updatefat (make.sh there: mkfs.fat and mtools, as
// genimage builds the real one).
func fatFixture(t *testing.T, name string) []byte {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "updatefat", name+".img.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const fixtureVersion = "VERSION=3.89.14\nPRODUCT=rpi3\nPLATFORM=rpi3\nVARIANT=lite\nLITE=2.1.0-rc.1\n"

// The VERSION file is read from the head of a FAT filesystem without mounting it: FAT12, FAT16
// and FAT32, among files with long names and after a directory, and from a root directory that
// spans clusters (the chain through the FAT).
func TestFatRootFile(t *testing.T) {
	for _, name := range []string{"fat12", "fat16", "fat32", "fat32-deep"} {
		t.Run(name, func(t *testing.T) {
			fs := fatFixture(t, name)
			if got := string(fatRootFile(fs, "VERSION")); got != fixtureVersion {
				t.Fatalf("VERSION: %q", got)
			}
			// only the head is needed: what the check keeps of a 256 MiB partition
			if len(fs) > bootHead {
				if got := string(fatRootFile(fs[:bootHead], "VERSION")); got != fixtureVersion {
					t.Errorf("from the first %d MiB: %q", bootHead>>20, got)
				}
			}
			if got := fatRootFile(fs, "CONFIG  TXT"); string(got) == "" {
				t.Errorf("config.txt (8.3 with an extension) not found")
			}
			for _, missing := range []string{"NOSUCH", "OVERLAYS", "INSIDE  TXT"} {
				if got := fatRootFile(fs, missing); got != nil {
					t.Errorf("%s: %q, want nothing (not a file of the root directory)", missing, got)
				}
			}
			// a head that ends before the file's cluster: nothing, and no panic
			for _, n := range []int{0, 100, 512, 513, 2048, 8192} {
				if n < len(fs) {
					_ = fatRootFile(fs[:n], "VERSION")
				}
			}
		})
	}
	// what is no FAT
	for name, fs := range map[string][]byte{
		"empty":             nil,
		"zeros":             make([]byte, 4096),
		"noise":             noise(8192),
		"signature only":    append(make([]byte, 510), 0x55, 0xAA),
		"an ext4 image":     append(append(make([]byte, 1024+0x38), 0x53, 0xEF), make([]byte, 4096)...),
		"absurd geometry":   absurdFat(),
		"a truncated FAT32": fatFixture(t, "fat32")[:600],
	} {
		if got := fatRootFile(fs, "VERSION"); got != nil {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// absurdFat is a boot sector with the signature and fields that make no filesystem.
func absurdFat() []byte {
	b := make([]byte, 4096)
	b[510], b[511] = 0x55, 0xAA
	binary.LittleEndian.PutUint16(b[11:], 512)
	b[13] = 3 // sectors per cluster: not a power of two
	binary.LittleEndian.PutUint16(b[14:], 1)
	b[16] = 2
	binary.LittleEndian.PutUint16(b[22:], 0xFFFF)
	return b
}

// releaseImage is an image as the build makes it: an MBR, the boot partition (a FAT fixture) at
// sector 1, a rootfs behind it.
func releaseImage(t *testing.T, fat string) []byte {
	t.Helper()
	boot := fatFixture(t, fat)
	const root = 1 << 20
	img := make([]byte, 512+len(boot)+root)
	put := func(n int, typ byte, start, size int) {
		e := img[446+16*n:]
		e[4] = typ
		binary.LittleEndian.PutUint32(e[8:], uint32(start/512))
		binary.LittleEndian.PutUint32(e[12:], uint32(size/512))
	}
	put(0, 0x0c, 512, len(boot))
	put(1, 0x83, 512+len(boot), root)
	img[510], img[511] = 0x55, 0xAA
	copy(img[512:], boot)
	copy(img[512+len(boot):], noise(4096))
	return img
}

// releaseZip packs an image the way the release does; edit changes the members before they are
// written (name -> body; a nil body drops the member).
func releaseZip(t *testing.T, img []byte, edit func(m map[string][]byte)) []byte {
	t.Helper()
	const name = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.img"
	sum := sha256.Sum256(img)
	m := map[string][]byte{
		name:             img,
		name + ".sha256": []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n"),
		"LICENSE":        []byte("license"),
		"EULA.de":        []byte("de"),
		"EULA.en":        []byte("en"),
	}
	if edit != nil {
		edit(m)
	}
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, n := range []string{name, name + ".sha256", "LICENSE", "EULA.de", "EULA.en", "extra.bin", "extra.bin.sha256"} {
		body, ok := m[n]
		if !ok || body == nil {
			continue
		}
		f, err := w.Create(n)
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

func writeTemp(t *testing.T, name string, body []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func checkCode(t *testing.T, err error, code string) *UpdateCheckError {
	t.Helper()
	var ce *UpdateCheckError
	if !errors.As(err, &ce) || ce.Code != code {
		t.Fatalf("err %v, want %s", err, code)
	}
	if ce.Error() == "" {
		t.Error("no message")
	}
	return ce
}

// openccu-lite task 531: the release zip is read in full - every member to its end, the image
// against the checksum the archive carries, the image's VERSION from its boot partition.
func TestVerifyZip(t *testing.T) {
	ctx := context.Background()
	for _, fat := range []string{"fat16", "fat32"} {
		img := releaseImage(t, fat)
		var calls int
		var last, total int64
		body := releaseZip(t, img, nil)
		zipSize := int64(len(body))
		c, err := verifyAt(ctx, writeTemp(t, "u.zip", body), "zip", func(done, of int64) {
			if done < last || of <= 0 || done > of {
				t.Errorf("progress %d of %d after %d", done, of, last)
			}
			calls, last, total = calls+1, done, of
		})
		if err != nil {
			t.Fatalf("%s: %v", fat, err)
		}
		want := ImageInfo{Version: "3.89.14", Lite: "2.1.0-rc.1", Product: "rpi3", Platform: "rpi3"}
		if c.Image == nil || *c.Image != want {
			t.Errorf("%s: image %+v, want %+v", fat, c.Image, want)
		}
		if c.BootSize != int64(len(img)-512-(1<<20)) || c.Members != 5 {
			t.Errorf("%s: boot %d, members %d", fat, c.BootSize, c.Members)
		}
		// the members' bytes and, for a zip the recovery installs from the archive, the file once more
		if calls == 0 || last != total || total != c.Bytes+zipSize {
			t.Errorf("%s: progress ended at %d of %d (%d bytes read, %d calls)", fat, last, total, c.Bytes, calls)
		}
	}

	img := releaseImage(t, "fat16")
	const name = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.img"
	t.Run("the image does not match its checksum", func(t *testing.T) {
		bad := releaseZip(t, img, func(m map[string][]byte) {
			m[name+".sha256"] = []byte(strings.Repeat("0", 64) + "  " + name + "\n")
		})
		_, err := verifyAt(ctx, writeTemp(t, "u.zip", bad), "zip", nil)
		if ce := checkCode(t, err, UpdateChecksum); ce.Detail["member"] != name {
			t.Errorf("detail %v", ce.Detail)
		}
	})
	t.Run("a checksum file names a member that is not there", func(t *testing.T) {
		bad := releaseZip(t, img, func(m map[string][]byte) {
			m["extra.bin.sha256"] = []byte(strings.Repeat("a", 64) + "  extra.bin\n")
		})
		_, err := verifyAt(ctx, writeTemp(t, "u.zip", bad), "zip", nil)
		if ce := checkCode(t, err, UpdateChecksum); ce.Detail["missing"] != true || ce.Detail["member"] != "extra.bin" {
			t.Errorf("detail %v", ce.Detail)
		}
	})
	t.Run("a second member with its own checksum, sha256sum's binary mark and ./", func(t *testing.T) {
		extra := noise(5000)
		sum := sha256.Sum256(extra)
		ok := releaseZip(t, img, func(m map[string][]byte) {
			m["extra.bin"] = extra
			m["extra.bin.sha256"] = []byte(strings.ToUpper(hex.EncodeToString(sum[:])) + " *./extra.bin\n")
		})
		if _, err := verifyAt(ctx, writeTemp(t, "u.zip", ok), "zip", nil); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the archive is damaged inside the image's data", func(t *testing.T) {
		body := releaseZip(t, img, nil)
		// the image is the first and by far the largest member: its data lies in the middle
		for i := len(body) / 2; i < len(body)/2+64; i++ {
			body[i] ^= 0xA5
		}
		_, err := verifyAt(ctx, writeTemp(t, "u.zip", body), "zip", nil)
		// a flipped byte ends as a decoding error, a CRC error - or as bytes that decode and
		// then do not match the checksum; every one of them is a refusal
		var ce *UpdateCheckError
		if !errors.As(err, &ce) || (ce.Code != UpdateDamaged && ce.Code != UpdateChecksum) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("the archive is cut short", func(t *testing.T) {
		body := releaseZip(t, img, nil)
		_, err := verifyAt(ctx, writeTemp(t, "u.zip", body[:len(body)*2/3]), "zip", nil)
		checkCode(t, err, UpdateDamaged)
	})
	t.Run("a zip without an image that can be read: checked, nothing known about its hardware", func(t *testing.T) {
		c, err := verifyAt(ctx, writeTemp(t, "u.zip", zipPadded("x.img", "EULA.en", "EULA.de")), "zip", nil)
		if err != nil || c.Image != nil || c.BootSize != 0 || c.Members != 3 {
			t.Fatalf("%+v %v", c, err)
		}
	})
	t.Run("a cancelled request ends the read", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := verifyAt(cctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("a disk image, a rootfs or a bootfs is not an archive", func(t *testing.T) {
		for _, kind := range []string{"image", "rootfs", "bootfs"} {
			if c, err := verifyAt(ctx, writeTemp(t, "u.img", mbrImage(3, 0x83)), kind, nil); err != nil || c == nil {
				t.Errorf("%s: %v", kind, err)
			}
		}
	})
}

// A large member is inflated by the system's unzip (Go's inflate is the slow part of the check on
// a small board): the same answers as with Go's reader - the image's checksum, its VERSION, the
// refusal of a wrong checksum and of damaged data - and Go's reader where there is no unzip.
func TestVerifyZipWithTheSystemsUnzip(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("no unzip on this machine")
	}
	oldFrom, oldProg := unzipFrom, unzipProgram
	t.Cleanup(func() { unzipFrom, unzipProgram = oldFrom, oldProg })
	unzipFrom = 1 << 20 // the fixture image is 17 MiB
	ctx := context.Background()
	img := releaseImage(t, "fat16")
	const name = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.img"
	// the path itself is taken: a marker program in place of unzip must be what inflates the image
	dir := t.TempDir()
	marker := filepath.Join(dir, "called")
	real, _ := exec.LookPath("unzip")
	wrapper := filepath.Join(dir, "unzip-wrapper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\necho \"$3\" >>"+marker+"\nexec "+real+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	unzipProgram = wrapper
	c, err := verifyAt(ctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Image == nil || c.Image.Lite != "2.1.0-rc.1" || c.Image.Platform != "rpi3" || c.Members != 5 {
		t.Errorf("%+v image %+v", c, c.Image)
	}
	if called, _ := os.ReadFile(marker); strings.TrimSpace(string(called)) != name {
		t.Errorf("unzip was called for %q, want the image alone", called)
	}
	// a wrong checksum beside the image
	bad := releaseZip(t, img, func(m map[string][]byte) { m[name+".sha256"] = []byte(strings.Repeat("0", 64) + "  " + name + "\n") })
	_, err = verifyAt(ctx, writeTemp(t, "u.zip", bad), "zip", nil)
	checkCode(t, err, UpdateChecksum)
	// damaged inside the image's data: whatever unzip says or writes, it is refused
	body := releaseZip(t, img, nil)
	for i := len(body) / 2; i < len(body)/2+64; i++ {
		body[i] ^= 0xA5
	}
	_, err = verifyAt(ctx, writeTemp(t, "u.zip", body), "zip", nil)
	var ce *UpdateCheckError
	if !errors.As(err, &ce) || (ce.Code != UpdateDamaged && ce.Code != UpdateChecksum) {
		t.Fatalf("damaged: %v", err)
	}
	// an unzip that writes the right number of wrong bytes and exits 0: the CRC-32 is compared here
	liar := filepath.Join(dir, "liar")
	if err := os.WriteFile(liar, []byte("#!/bin/sh\nhead -c "+strconv.Itoa(len(img))+" /dev/zero\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	unzipProgram = liar
	_, err = verifyAt(ctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil)
	checkCode(t, err, UpdateDamaged)
	// an unzip that fails after the right bytes: its exit is the refusal
	failing := filepath.Join(dir, "failing")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\n"+real+" \"$@\"\necho 'crc error' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	unzipProgram = failing
	_, err = verifyAt(ctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil)
	if ce := checkCode(t, err, UpdateDamaged); !strings.Contains(ce.Error(), "crc error") {
		t.Errorf("message: %v", ce)
	}
	// no unzip at all: Go reads the member, the answer is the same
	unzipProgram = filepath.Join(dir, "not-there")
	if c, err := verifyAt(ctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil); err != nil || c.Image == nil {
		t.Fatalf("without unzip: %+v %v", c, err)
	}
	// a cancelled request ends the process with the read
	unzipProgram = wrapper
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := verifyAt(cctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil); err == nil {
		t.Error("a cancelled check went through")
	}
}

// A large member is hashed by the system's sha256sum (Go's SHA-256 is slow on a board without
// SHA-2 instructions): the same digest, so the same verdicts; a sha256sum that fails is no
// verdict on the file; without one Go computes it.
func TestVerifyZipWithTheSystemsSha256sum(t *testing.T) {
	real, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("no sha256sum on this machine")
	}
	oldFrom, oldUnzip, oldSum := unzipFrom, unzipProgram, sha256Program
	t.Cleanup(func() { unzipFrom, unzipProgram, sha256Program = oldFrom, oldUnzip, oldSum })
	unzipFrom, unzipProgram = 1<<20, "" // Go inflates; the hashing is what is looked at
	ctx := context.Background()
	img := releaseImage(t, "fat16")
	const name = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.img"
	dir := t.TempDir()
	marker := filepath.Join(dir, "called")
	wrapper := filepath.Join(dir, "sha256sum-wrapper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\necho called >>"+marker+"\nexec "+real+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sha256Program = wrapper
	if c, err := verifyAt(ctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil); err != nil || c.Image == nil {
		t.Fatalf("%+v %v", c, err)
	}
	// once: for the image, not for the small members
	if called, _ := os.ReadFile(marker); strings.Count(string(called), "called") != 1 {
		t.Errorf("sha256sum was called %q", called)
	}
	// the program's digest is the one held against the archive's: a wrong checksum is refused
	bad := releaseZip(t, img, func(m map[string][]byte) { m[name+".sha256"] = []byte(strings.Repeat("0", 64) + "  " + name + "\n") })
	_, err = verifyAt(ctx, writeTemp(t, "u.zip", bad), "zip", nil)
	checkCode(t, err, UpdateChecksum)
	// a sha256sum that fails, or prints no digest: the check could not be done - not "damaged"
	for _, script := range []string{"#!/bin/sh\ncat >/dev/null\nexit 1\n", "#!/bin/sh\ncat >/dev/null\necho nonsense\n", "#!/bin/sh\nexit 0\n"} {
		broken := filepath.Join(dir, "broken")
		if err := os.WriteFile(broken, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		sha256Program = broken
		_, err := verifyAt(ctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil)
		var ce *UpdateCheckError
		if err == nil || errors.As(err, &ce) || !strings.Contains(err.Error(), "could not be computed") {
			t.Errorf("%q: %v", script, err)
		}
	}
	// none at all: Go's digest
	sha256Program = filepath.Join(dir, "not-there")
	if _, err := verifyAt(ctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil); err != nil {
		t.Fatal(err)
	}
	sha256Program = ""
	if _, err := verifyAt(ctx, writeTemp(t, "u.zip", releaseZip(t, img, nil)), "zip", nil); err != nil {
		t.Fatal(err)
	}
}

// tgzOf is a tar.gz of the members given (name -> body), in the order of names.
func tgzOf(names []string, m map[string][]byte) []byte {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, n := range names {
		_ = tw.WriteHeader(&tar.Header{Name: n, Size: int64(len(m[n])), Mode: 0o644, Typeflag: tar.TypeReg})
		_, _ = tw.Write(m[n])
	}
	_ = tw.Close()
	_ = gz.Close()
	return b.Bytes()
}

// The CCU3's in-place package is a tar.gz with one checksum file over its members
// ("<hash>  ./<name>"), which the recovery holds with sha256sum -c after unpacking.
func TestVerifyTar(t *testing.T) {
	ctx := context.Background()
	rootfs, script := noise(40000), []byte("#!/bin/sh\n")
	sums := func(m map[string][]byte, names ...string) []byte {
		var out strings.Builder
		for _, n := range names {
			s := sha256.Sum256(m[n])
			out.WriteString(hex.EncodeToString(s[:]) + "  ./" + n + "\n")
		}
		return []byte(out.String())
	}
	m := map[string][]byte{"rootfs.ext4.gz": rootfs, "update_script": script, "EULA.de": []byte("de")}
	m["rpi3-2.1.0.sha256"] = sums(m, "rootfs.ext4.gz", "update_script", "EULA.de")
	names := []string{"./EULA.de", "./rootfs.ext4.gz", "./update_script", "./rpi3-2.1.0.sha256"}
	body := func(m map[string][]byte) []byte {
		mm := map[string][]byte{}
		for _, n := range names {
			mm[n] = m[strings.TrimPrefix(n, "./")]
		}
		return tgzOf(names, mm)
	}
	var seen int64
	c, err := verifyAt(ctx, writeTemp(t, "u.tgz", body(m)), "tar", func(done, total int64) { seen = total })
	if err != nil || c.Members != 4 || c.Image != nil {
		t.Fatalf("%+v %v", c, err)
	}
	if seen <= 0 {
		t.Error("no progress")
	}
	t.Run("a member that differs from the checksum file", func(t *testing.T) {
		bad := map[string][]byte{}
		for k, v := range m {
			bad[k] = v
		}
		bad["rootfs.ext4.gz"] = noise(40001)
		_, err := verifyAt(ctx, writeTemp(t, "u.tgz", body(bad)), "tar", nil)
		if ce := checkCode(t, err, UpdateChecksum); ce.Detail["member"] != "rootfs.ext4.gz" {
			t.Errorf("detail %v", ce.Detail)
		}
	})
	t.Run("cut short", func(t *testing.T) {
		b := body(m)
		_, err := verifyAt(ctx, writeTemp(t, "u.tgz", b[:len(b)-200]), "tar", nil)
		checkCode(t, err, UpdateDamaged)
	})
	t.Run("damaged in the middle", func(t *testing.T) {
		b := body(m)
		for i := len(b) / 2; i < len(b)/2+32; i++ {
			b[i] ^= 0x5A
		}
		_, err := verifyAt(ctx, writeTemp(t, "u.tgz", b), "tar", nil)
		var ce *UpdateCheckError
		if !errors.As(err, &ce) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("a plain tar", func(t *testing.T) {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		_ = tw.WriteHeader(&tar.Header{Name: "EULA.de", Size: 2, Mode: 0o644, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("de"))
		_ = tw.Close()
		if c, err := verifyAt(ctx, writeTemp(t, "u.tar", b.Bytes()), "tar", nil); err != nil || c.Members != 1 {
			t.Fatalf("%+v %v", c, err)
		}
	})
}

// systemWith is a root with a /VERSION of the platform and, when bootMiB is not 0, a /boot
// partition of that size as /proc/mounts and /sys tell it.
func systemWith(t *testing.T, platform string, bootMiB int64) Root {
	t.Helper()
	files := map[string]string{
		"usr/local/.keep": "",
		"VERSION":         "VERSION=3.89.14\nPRODUCT=" + platform + "\nPLATFORM=" + platform + "\nVARIANT=lite\nLITE=2.1.0-rc.0\n",
	}
	if bootMiB != 0 {
		files["proc/mounts"] = "/dev/root / ext4 ro 0 0\n/dev/mmcblk0p1 /boot vfat ro 0 0\n/dev/mmcblk0p3 /usr/local ext4 rw 0 0\n"
		files["sys/class/block/mmcblk0p1/size"] = strconv.FormatInt(bootMiB*2048, 10) + "\n"
	}
	return rootWith(t, files)
}

// What the recovery would refuse is refused when the file is staged - and nothing of it stays -
// and again before the reboot, for a file that is not the one that was checked.
func TestStagedUpdateIsChecked(t *testing.T) {
	old := updateFree
	updateFree = func(string) (int64, error) { return 1 << 40, nil }
	t.Cleanup(func() { updateFree = old })
	ctx := context.Background()
	const file = "openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip"
	img := releaseImage(t, "fat16")
	good := releaseZip(t, img, nil)
	nothingLeft := func(t *testing.T, r Root) {
		t.Helper()
		if r.StagedSystemUpdate() != nil {
			t.Error("staged anyway")
		}
		if left, _ := os.ReadDir(r.join("/usr/local/tmp")); len(left) != 0 {
			t.Errorf("the refused file stayed: %v", left)
		}
		if _, err := os.Stat(r.join(recoveryFlag)); !os.IsNotExist(err) {
			t.Error("the recovery marker is set")
		}
	}

	t.Run("this hardware's image: staged, checked, the image's own version known", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		u, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good))
		if err != nil {
			t.Fatal(err)
		}
		if !u.Checked || u.Image == nil || u.Image.Lite != "2.1.0-rc.1" || u.Image.Platform != "rpi3" {
			t.Errorf("%+v image %+v", u, u.Image)
		}
		if st := r.StagedSystemUpdate(); st == nil || !st.Checked || st.Image == nil || st.Image.Lite != "2.1.0-rc.1" {
			t.Errorf("the staged view: %+v", st)
		}
		if err := r.ArmSystemUpdate(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(r.join(recoveryFlag)); err != nil {
			t.Error("not armed")
		}
	})
	t.Run("another board's image", func(t *testing.T) {
		r := systemWith(t, "rpi4", 16)
		_, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good))
		ce := checkCode(t, err, UpdatePlatform)
		if ce.Detail["image"] != "rpi3" || ce.Detail["system"] != "rpi4" {
			t.Errorf("detail %v", ce.Detail)
		}
		nothingLeft(t, r)
	})
	t.Run("a boot partition of another size", func(t *testing.T) {
		r := systemWith(t, "rpi3", 256)
		_, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good))
		ce := checkCode(t, err, UpdateBootSize)
		if ce.Detail["image"] != int64(16<<20) || ce.Detail["system"] != int64(256<<20) {
			t.Errorf("detail %v", ce.Detail)
		}
		nothingLeft(t, r)
	})
	t.Run("a system that cannot tell its boot partition (a container) refuses nothing for it", func(t *testing.T) {
		r := systemWith(t, "rpi3", 0)
		if _, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a wrong checksum in the archive", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		bad := releaseZip(t, img, func(m map[string][]byte) {
			m["openccu-lite-aarch64-rpi3-2.1.0-rc.1.img.sha256"] = []byte(strings.Repeat("0", 64) + "  openccu-lite-aarch64-rpi3-2.1.0-rc.1.img\n")
		})
		_, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(bad))
		checkCode(t, err, UpdateChecksum)
		nothingLeft(t, r)
	})
	t.Run("the file changed after it was staged: read again before the reboot, refused, not armed", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		if _, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good)); err != nil {
			t.Fatal(err)
		}
		path := r.join("/usr/local/tmp/" + file)
		bad := bytes.Clone(good)
		for i := len(bad) / 2; i < len(bad)/2+64; i++ {
			bad[i] ^= 0xA5
		}
		if err := os.WriteFile(path, bad, 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(path, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
		if st := r.StagedSystemUpdate(); st == nil || st.Checked {
			t.Errorf("a changed file still counts as checked: %+v", st)
		}
		err := r.ArmSystemUpdate(ctx)
		var ce *UpdateCheckError
		if !errors.As(err, &ce) {
			t.Fatalf("armed a damaged file: %v", err)
		}
		if _, err := os.Stat(r.join(recoveryFlag)); !os.IsNotExist(err) {
			t.Error("the recovery marker is set")
		}
	})
	t.Run("a file occulited has not read (restarted since): checked before the reboot, then armed", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		if _, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good)); err != nil {
			t.Fatal(err)
		}
		checkedMu.Lock()
		clear(checked)
		checkedMu.Unlock()
		if st := r.StagedSystemUpdate(); st == nil || st.Checked {
			t.Fatalf("checked without a check: %+v", st)
		}
		if err := r.ArmSystemUpdate(ctx); err != nil {
			t.Fatal(err)
		}
		if st := r.StagedSystemUpdate(); st == nil || !st.Checked || !st.RecoveryArmed {
			t.Errorf("after the install's check: %+v", st)
		}
	})
	t.Run("the hardware is asked again before the reboot", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		if _, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.join("/VERSION"), []byte("VERSION=3.89.14\nPRODUCT=rpi4\nPLATFORM=rpi4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		checkCode(t, r.ArmSystemUpdate(ctx), UpdatePlatform)
	})
	t.Run("the staged file is gone", func(t *testing.T) {
		r := systemWith(t, "rpi3", 16)
		if _, err := r.StageSystemUpdate(ctx, file, 0, bytes.NewReader(good)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(r.join("/usr/local/tmp/" + file)); err != nil {
			t.Fatal(err)
		}
		checkCode(t, r.ArmSystemUpdate(ctx), UpdateMissing)
		if _, err := os.Stat(r.join(recoveryFlag)); !os.IsNotExist(err) {
			t.Error("the recovery marker is set")
		}
	})
}

// The boot partition's size comes from the mount table and sysfs; whatever cannot be read is
// "unknown", never a size.
func TestBootPartitionSize(t *testing.T) {
	if n := systemWith(t, "rpi3", 256).bootPartitionSize(); n != 256<<20 {
		t.Errorf("%d", n)
	}
	for name, files := range map[string]map[string]string{
		"no mount table":       {"VERSION": "x"},
		"no /boot":             {"proc/mounts": "/dev/root / ext4 ro 0 0\n"},
		"not a device":         {"proc/mounts": "tmpfs /boot tmpfs rw 0 0\n"},
		"no size in sysfs":     {"proc/mounts": "/dev/mmcblk0p1 /boot vfat ro 0 0\n"},
		"a size that is none":  {"proc/mounts": "/dev/mmcblk0p1 /boot vfat ro 0 0\n", "sys/class/block/mmcblk0p1/size": "many\n"},
		"a path in the device": {"proc/mounts": "/dev/../etc/x /boot vfat ro 0 0\n", "sys/class/block/x/size": "100\n"},
	} {
		if n := rootWith(t, files).bootPartitionSize(); n != 0 {
			t.Errorf("%s: %d", name, n)
		}
	}
}

// verifyAt is verifyUpdate for a file that will lie in the update directory under its own name.
func verifyAt(ctx context.Context, path, kind string, progress verifyProgress) (*updateCheck, error) {
	return verifyUpdate(ctx, path, filepath.Join(updateDir, filepath.Base(path)), kind, "", progress)
}
