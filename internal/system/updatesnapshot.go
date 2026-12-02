package system

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
)

// What an update must leave as it was (openccu-lite task 532): the pieces of a snapshot that
// come from the filesystem. The services and the addons come from their managers.

// UpdateKeptConfigs are the files no system update may change: the radio's identity, its keys,
// its address and the BidCos daemon's configuration - a lost pairing begins with one of them.
// Files a release may migrate on purpose (the interface list, occulited's own configuration and
// names) are not among them, or the check would report them after every such release (the
// maintainer, 2026-12-02, task 532).
var UpdateKeptConfigs = []string{
	"/etc/config/ids",
	"/etc/config/keys",
	"/etc/config/hmip_address.conf",
	"/etc/config/rfd.conf",
}

// ConfigChecksums is path -> sha256 for the files given, "" for one that is not there or cannot
// be read.
func (r Root) ConfigChecksums(paths []string) map[string]string {
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		out[p] = ""
		f, err := os.Open(r.join(p))
		if err != nil {
			continue
		}
		h := sha256.New()
		_, err = io.Copy(h, io.LimitReader(f, 64<<20))
		f.Close()
		if err == nil {
			out[p] = hex.EncodeToString(h.Sum(nil))
		}
	}
	return out
}

// BootVersion is the release the boot partition carries (/boot/VERSION), as Version.Full names
// the running one; "" when the partition has none (a container).
func (r Root) BootVersion() string {
	var v Version
	for k, val := range readKV(r.join("/boot/VERSION")) {
		switch k {
		case "VERSION":
			v.Version = val
		case "LITE":
			v.Lite = val
		}
	}
	return v.Full()
}

// RootReadOnly reports whether / is mounted read-only; known is false when the mount table
// cannot be read or names no root.
func (r Root) RootReadOnly() (ro, known bool) {
	b, err := os.ReadFile(r.join("/proc/mounts"))
	if err != nil {
		return false, false
	}
	// the last line for / is the one in effect
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] != "/" {
			continue
		}
		known, ro = true, false
		for _, o := range strings.Split(f[3], ",") {
			if o == "ro" {
				ro = true
			}
		}
	}
	return ro, known
}
