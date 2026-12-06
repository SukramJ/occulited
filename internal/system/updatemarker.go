package system

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// What occulited checked is handed to the recovery (occulited task 223).
//
// The recovery read a release zip's image twice: once in full against the archive's checksum
// before anything was written, a second time into the rootfs partition, hashed again. The first
// of the two repeats what occulited did before the reboot. So, when the update is armed, occulited
// leaves a marker beside the link: which file it checked and that file's sha256. It is written
// only after the full check (updateverify.go) - the image inflated and hashed against the
// checksum the archive carries for it - so nothing is written by the recovery before the image's
// own checksum has been verified, here or there.
//
// The recovery does not believe the marker, it holds the file against it: it hashes the archive
// anyway (the checksum its log shows), and only when that is the marker's sha256 - the bytes are
// the ones that were checked here - it leaves out its own pass over the whole image. With no
// marker, another file, another checksum or another image name in it, it reads the image in full
// as before. The pass that writes the image compares its checksum in every case.
//
// The marker gives nobody a new power: it is written through the helper as root, like the link
// and the recovery flag, and whoever can write those can write the archive and the checksum in it
// as well - the archives are not signed.

// updateMarker is the marker's path, beside the link.
const updateMarker = "/usr/local/.firmwareUpdate.checked"

// markerText is the marker for a checked file: lines of KEY=value in the characters the
// recovery's shell takes without quoting. "" when there is nothing to hand over - no archive
// checksum, or a file the recovery does not install from the archive.
func markerText(recoveryPath string, st os.FileInfo, c *updateCheck) string {
	if c == nil || c.Stream == nil || !sha256Re.MatchString(c.ArchiveSHA256) || !sha256Re.MatchString(c.Stream.SHA256) {
		return ""
	}
	if !streamPathRe.MatchString(recoveryPath) || !streamMemberRe.MatchString(c.Stream.Member) {
		return ""
	}
	return strings.Join([]string{
		"CHECK_FORMAT=1",
		"CHECK_ARCHIVE=" + recoveryPath,
		fmt.Sprintf("CHECK_SIZE=%d", st.Size()),
		fmt.Sprintf("CHECK_MTIME=%d", st.ModTime().Unix()),
		"CHECK_SHA256=" + c.ArchiveSHA256,
		"CHECK_MEMBER=" + c.Stream.Member,
		"CHECK_MEMBER_SHA256=" + c.Stream.SHA256,
		"",
	}, "\n")
}

// writeUpdateMarker leaves the marker for the staged file, or removes an older one when there is
// nothing to hand over. A marker that cannot be written costs the recovery's own pass, never the
// update: the error is the caller's to note, not to fail on.
func (r Root) writeUpdateMarker(path string, c *updateCheck) error {
	marker := r.join(updateMarker)
	st, err := os.Stat(path)
	text := ""
	if err == nil {
		text = markerText(filepath.Join(updateDir, filepath.Base(path)), st, c)
	}
	if text == "" {
		r.removeUpdateMarker()
		return err
	}
	if err := Priv.WriteFile(marker, []byte(text), 0o644); err != nil {
		r.removeUpdateMarker()
		return err
	}
	return nil
}

// DropStaleUpdateMarker removes the marker when no update is staged (occulited task 228): a
// recovery from before task 223 installs an update and leaves the marker it does not know behind.
// Harmless - the next staging or a discard takes it away, and a recovery holds the file against
// it - but it says "checked" with nothing there. true when it was removed. Called once at start.
func (r Root) DropStaleUpdateMarker() (bool, error) {
	if _, err := os.Lstat(r.join(updateLink)); err == nil {
		return false, nil // staged, the marker may be its own
	}
	if _, err := os.Lstat(r.join(updateMarker)); err != nil {
		return false, nil
	}
	if err := remove(r.join(updateMarker)); err != nil {
		return false, err
	}
	return true, nil
}

func (r Root) removeUpdateMarker() {
	if _, err := os.Lstat(r.join(updateMarker)); err == nil {
		_ = remove(r.join(updateMarker))
	}
}

// hashFile is the sha256 of the file: the archive's checksum for the marker when no published
// checksum stands for it (an upload, a feed without one).
func hashFile(ctx context.Context, path string, progress verifyProgress) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", damaged("the archive", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", damaged("the archive", err)
	}
	h := newSideHash(ctx, uint64(st.Size()) >= unzipFrom)
	buf := make([]byte, 1<<20)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			h.sum()
			return "", err
		}
		k, rerr := f.Read(buf)
		if k > 0 {
			h.write(buf[:k])
			n += int64(k)
			if progress != nil {
				progress(n, st.Size())
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			h.sum()
			return "", damaged("the archive", rerr)
		}
	}
	sum := h.sum()
	if sum == "" {
		return "", fmt.Errorf("the checksum of %s could not be computed", path)
	}
	return sum, nil
}
