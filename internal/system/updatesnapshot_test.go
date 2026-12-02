package system

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// The filesystem's part of an update's snapshot (openccu-lite task 532): the checksums of the
// files no update may change, the boot partition's release, and whether / is read-only.
func TestUpdateSnapshotPieces(t *testing.T) {
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	r := rootWith(t, map[string]string{
		"etc/config/ids":      "identity of the radio\n",
		"etc/config/rfd.conf": "",
		"boot/VERSION":        "VERSION=3.89.14\nPRODUCT=rpi3\nPLATFORM=rpi3\nVARIANT=lite\nLITE=2.1.0-rc.1\n",
		"proc/mounts":         "rootfs / rootfs rw 0 0\n/dev/root / ext4 ro,noatime,nodiratime 0 0\n/dev/mmcblk0p3 /usr/local ext4 rw,noatime 0 0\n",
	})
	got := r.ConfigChecksums([]string{"/etc/config/ids", "/etc/config/rfd.conf", "/etc/config/keys"})
	if got["/etc/config/ids"] != sum("identity of the radio\n") || got["/etc/config/rfd.conf"] != sum("") {
		t.Errorf("checksums: %v", got)
	}
	if v, ok := got["/etc/config/keys"]; !ok || v != "" {
		t.Errorf("a file that is not there: %q %v, want an empty entry", v, ok)
	}
	// task 532: the radio's identity only - files a release may migrate are not kept
	if strings.Join(UpdateKeptConfigs, " ") != "/etc/config/ids /etc/config/keys /etc/config/hmip_address.conf /etc/config/rfd.conf" {
		t.Errorf("the kept files: %v", UpdateKeptConfigs)
	}
	if v := r.BootVersion(); v != "2.1.0-rc.1" {
		t.Errorf("boot version %q", v)
	}
	// the last line for / is the one in effect
	if ro, known := r.RootReadOnly(); !ro || !known {
		t.Errorf("root read-only: %v %v", ro, known)
	}

	for name, c := range map[string]struct {
		files   map[string]string
		ro      bool
		known   bool
		version string
	}{
		"an OpenCCU boot partition":     {map[string]string{"boot/VERSION": "VERSION=3.89.14.20261001\nPRODUCT=rpi3\n", "proc/mounts": "/dev/root / ext4 rw,noatime 0 0\n"}, false, true, "3.89.14.20261001"},
		"a container: no boot, no root": {map[string]string{"proc/mounts": "tmpfs /run tmpfs rw 0 0\n"}, false, false, ""},
		"no mount table":                {map[string]string{"VERSION": "x"}, false, false, ""},
		"ro as part of another option":  {map[string]string{"proc/mounts": "/dev/root / ext4 rw,errors=remount-ro 0 0\n"}, false, true, ""},
	} {
		r := rootWith(t, c.files)
		if ro, known := r.RootReadOnly(); ro != c.ro || known != c.known {
			t.Errorf("%s: read-only %v known %v", name, ro, known)
		}
		if v := r.BootVersion(); v != c.version {
			t.Errorf("%s: boot version %q", name, v)
		}
	}
}
