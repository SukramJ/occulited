package system

import (
	"archive/zip"
	"bufio"
	"encoding/binary"
	"io"
	"regexp"
	"strings"
)

// The recovery installs a release zip from the archive itself (openccu-lite task 530): it does not
// unpack the image beside the zip any more, it streams it - once through sha256sum, keeping only
// the bytes before the boot partition and the boot partition (to read the image's PLATFORM), and a
// second time into the rootfs partition. What it needs on the userfs is therefore the boot
// partition's end, not the image's size.
//
// It does so only for a zip of the release's shape, and zipStream decides that exactly as the
// recovery's zip_stream_probe does (fwinstall.sh): everything else is still unpacked, and needs
// the room for it. The two are kept alike by the same fixtures: internal/system/testdata/
// updatestream/ with its verdicts.txt is read by TestZipStreamFixtures here and by the fork's
// lite-fwinstall-stream-test.sh, which runs the shell function on them.

// streamLayout is what the recovery reads from a zip it installs without unpacking.
type streamLayout struct {
	// Member is the image's name in the zip, Size its length.
	Member string
	Size   int64
	// SHA256 is the checksum the archive carries for it (<Member>.sha256).
	SHA256 string
	// The image's first two partitions, in bytes.
	BootStart, BootSize int64
	RootStart, RootSize int64
}

// keep is what the recovery writes to the userfs for this update: the image's head and its boot
// partition.
func (l *streamLayout) keep() int64 { return l.BootStart + l.BootSize }

const (
	streamMiB = 1 << 20
	// the recovery keeps the bytes before the boot partition (the boot loader's sectors on some
	// boards); it refuses a head larger than this
	streamMaxHead = 64 * streamMiB
)

var (
	// one image, plainly named, at the zip's top (the recovery reads "unzip -l" with awk)
	streamMemberRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*\.img$`)
	// the path the recovery is given: its description file takes plain paths only
	streamPathRe = regexp.MustCompile(`^[A-Za-z0-9._+/-]+$`)
	sha256Re     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// zipStream reports the layout of a zip the recovery installs from the archive, nil for one it
// unpacks. recoveryPath is the file's path as the recovery will see it (/usr/local/tmp/<name>).
func zipStream(path, recoveryPath string) *streamLayout {
	if !streamPathRe.MatchString(recoveryPath) {
		return nil
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil
	}
	defer zr.Close()
	var img *zip.File
	for _, e := range zr.File {
		if streamMemberRe.MatchString(e.Name) {
			if img != nil {
				return nil // two images
			}
			img = e
		}
	}
	if img == nil {
		return nil
	}
	l := &streamLayout{Member: img.Name, Size: int64(img.UncompressedSize64)}
	if l.SHA256 = zipFirstWord(zr, img.Name+".sha256"); !sha256Re.MatchString(l.SHA256) {
		return nil
	}
	// the image's partition table: its first sector
	rc, err := img.Open()
	if err != nil {
		return nil
	}
	mbr := make([]byte, 512)
	_, err = io.ReadFull(rc, mbr)
	rc.Close()
	if err != nil || mbr[510] != 0x55 || mbr[511] != 0xAA {
		return nil
	}
	t1, bs, bz := mbrPart(mbr, 1)
	t2, rs, rz := mbrPart(mbr, 2)
	// FAT (0x0b, 0x0c, 0x0e) first, Linux (0x83) second
	if (t1 != 0x0b && t1 != 0x0c && t1 != 0x0e) || t2 != 0x83 {
		return nil
	}
	if bs <= 0 || bz <= 0 || rs <= 0 || rz <= 0 {
		return nil
	}
	// the partitions are read from the stream in MiB blocks
	if bz%streamMiB != 0 || rz%streamMiB != 0 {
		return nil
	}
	if bs > streamMaxHead || bs+bz > rs || rs+rz > l.Size {
		return nil
	}
	l.BootStart, l.BootSize, l.RootStart, l.RootSize = bs, bz, rs, rz
	return l
}

// mbrPart reads a primary partition's type, start and size (bytes) from an MBR sector.
func mbrPart(mbr []byte, n int) (typ byte, start, size int64) {
	e := mbr[446+16*(n-1):]
	return e[4], int64(binary.LittleEndian.Uint32(e[8:12])) * 512, int64(binary.LittleEndian.Uint32(e[12:16])) * 512
}

// zipFirstWord is the first word of a member's first line, in lower case ("" when the member is
// missing or unreadable): the checksum in a sha256sum file.
func zipFirstWord(zr *zip.ReadCloser, name string) string {
	for _, e := range zr.File {
		if e.Name != name {
			continue
		}
		rc, err := e.Open()
		if err != nil {
			return ""
		}
		defer rc.Close()
		line, _ := bufio.NewReader(io.LimitReader(rc, 4096)).ReadString('\n')
		if f := strings.Fields(line); len(f) > 0 {
			return strings.ToLower(f[0])
		}
		return ""
	}
	return ""
}
