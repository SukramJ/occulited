package system

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The staged update is checked in full before the system reboots into its recovery (openccu-lite
// task 531). Until then occulited looked at a zip's member names, the file's board by its name and
// the room on the userfs; whether the archive could be read to its end, whether the image in it
// matched its checksum and whether it was this board's, only the recovery found out - after the
// system had gone down for it, and "[5/6] Verifying uploaded data" failing there cost a reboot
// into the recovery and one back for nothing.
//
// verifyUpdate reads the staged file once, the way the recovery will:
//
//   - every member of a zip or a tar to its end (the zip's CRC-32s, gzip's, the tar's structure);
//   - every "<name>.sha256" in it against the member it names, as the recovery's "sha256sum -c"
//     does - for a release zip that is the image;
//   - the image's partition table and, from its boot partition's FAT, the VERSION file: the
//     PLATFORM the recovery compares with its own, and the version the image really is.
//
// What the recovery refuses is refused here with the reason (UpdateCheckError); what occulited
// cannot read (a boot partition that is no FAT it knows) is left to the recovery, which keeps
// every check of its own. The result is kept in memory for the file as it lies there (size and
// time), so the check before the reboot does not read 2.4 GB a second time.
//
// What was checked here is handed to the recovery (occulited task 223, updatemarker.go), which
// then reads the image once, while it writes it, not twice.

// UpdateCheckError: the staged update would be refused by the recovery; Code is the API's error
// code, Detail what the page words it with.
type UpdateCheckError struct {
	Code   string
	Detail map[string]any
	msg    string
}

func (e *UpdateCheckError) Error() string { return e.msg }

// The codes of an UpdateCheckError.
const (
	// UpdateDamaged: the archive cannot be read to its end (a CRC error, a short file).
	UpdateDamaged = "update-damaged"
	// UpdateChecksum: a member does not match the checksum the archive carries for it.
	UpdateChecksum = "update-checksum"
	// UpdatePlatform: the image is another board's.
	UpdatePlatform = "update-platform"
	// UpdateBootSize: the image's boot partition has another size than this system's.
	UpdateBootSize = "update-boot-size"
	// UpdateMissing: the staged link points to a file that is gone.
	UpdateMissing = "update-missing"
	// UpdateRejected: the file is no firmware update the recovery installs (Detail's reason: kind,
	// no-eula, no-image, disk-image, ext4-label).
	UpdateRejected = "update-rejected"
)

// ImageInfo is what an update's image says about itself: its boot partition's VERSION file.
type ImageInfo struct {
	// Version is the base version (VERSION=), Lite the openccu-lite release (LITE=, empty in an
	// OpenCCU image), Product and Platform the board.
	Version  string `json:"version,omitempty"`
	Lite     string `json:"lite,omitempty"`
	Product  string `json:"product,omitempty"`
	Platform string `json:"platform,omitempty"`
}

// updateCheck is the result of verifyUpdate for one file.
type updateCheck struct {
	// Image is nil when the file holds no image whose VERSION could be read.
	Image *ImageInfo
	// BootSize is the image's boot partition in bytes, 0 when unknown.
	BootSize int64
	// Members is how many archive members were read, Bytes their unpacked total.
	Members int
	Bytes   int64
	// ArchiveSHA256 is the sha256 of the whole file as it lay there when it was checked, Stream
	// the layout the recovery installs it by: together they are the marker the recovery reads
	// (updatemarker.go). Empty and nil for a file the recovery unpacks or writes as it is.
	ArchiveSHA256 string
	Stream        *streamLayout
}

// the checks kept for the staged file: path -> (size, mtime, result)
var (
	checkedMu sync.Mutex
	checked   = map[string]checkedFile{}
)

type checkedFile struct {
	size  int64
	mtime time.Time
	check *updateCheck
}

func rememberCheck(path string, c *updateCheck) {
	st, err := os.Stat(path)
	if err != nil {
		return
	}
	checkedMu.Lock()
	// one staged update at a time: an older entry is of a file that is gone
	clear(checked)
	checked[path] = checkedFile{st.Size(), st.ModTime(), c}
	checkedMu.Unlock()
}

func recalledCheck(path string) *updateCheck {
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	checkedMu.Lock()
	defer checkedMu.Unlock()
	if c, ok := checked[path]; ok && c.size == st.Size() && c.mtime.Equal(st.ModTime()) {
		return c.check
	}
	return nil
}

// verifyProgress is told how many bytes of how many were read (nil: nobody listens).
type verifyProgress = func(done, total int64)

// verifyUpdate reads the file in full and checks it as described above. kind is detectUpdateKind's.
// recoveryPath is the file's path as the recovery will see it; when the recovery installs the zip
// from the archive, the file's own sha256 is kept as well, for the marker (updatemarker.go).
// published is the checksum the release publishes for the file when the download hashed to it
// (occulited task 223): it is the sha256 of the bytes written here, so the file is not read a
// second time for it. "" (an upload, a feed without a checksum, a check before the reboot): the
// file is hashed after its members.
func verifyUpdate(ctx context.Context, path, recoveryPath, kind, published string, progress verifyProgress) (*updateCheck, error) {
	switch kind {
	case "zip":
		layout := zipStream(path, recoveryPath)
		if layout == nil {
			return verifyZip(ctx, path, progress)
		}
		st, err := os.Stat(path)
		if err != nil {
			return nil, damaged("the archive", err)
		}
		// without a published checksum the archive's own after its members: one more read of
		// the file, counted in the progress
		extra := st.Size()
		if published != "" {
			extra = 0
		}
		var members int64
		c, err := verifyZip(ctx, path, func(done, total int64) {
			members = total
			if progress != nil {
				progress(done, total+extra)
			}
		})
		if err != nil {
			return nil, err
		}
		sum := published
		if sum == "" {
			if sum, err = hashFile(ctx, path, func(done, total int64) {
				if progress != nil {
					progress(members+done, members+total)
				}
			}); err != nil {
				return nil, err
			}
		}
		// the file is the one the members were read from (it lies in occulited's hands; the
		// recovery hashes it again whatever is said here)
		if now, err := os.Stat(path); err != nil || now.Size() != st.Size() || !now.ModTime().Equal(st.ModTime()) {
			return nil, damaged("the archive", errors.New("the file changed while it was checked"))
		}
		c.ArchiveSHA256, c.Stream = sum, layout
		return c, nil
	case "tar":
		return verifyTar(ctx, path, progress)
	}
	// a disk image, a rootfs or a bootfs is written as it is; the recovery checks its structure
	return &updateCheck{}, nil
}

func damaged(what string, err error) error {
	return &UpdateCheckError{Code: UpdateDamaged, Detail: map[string]any{"member": what}, msg: fmt.Sprintf("the update file is damaged: %s: %v", what, err)}
}

// sumFile is a "<name>.sha256" as sha256sum writes it: lines of "<hex>  <name>" (a "*" before a
// binary-mode name, a "./" before a name from the build's directory).
func sumFile(body []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || !sha256Re.MatchString(strings.ToLower(f[0])) {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(strings.Join(f[1:], " "), "*"), "./")
		out[name] = strings.ToLower(f[0])
	}
	return out
}

// checkSums holds every checksum file's claims against what the members hashed to: a named
// member that is missing or differs is what the recovery's "sha256sum -c" fails on.
func checkSums(sums map[string][]byte, got map[string]string) error {
	for file, body := range sums {
		for name, want := range sumFile(body) {
			have, ok := got[name]
			if !ok {
				return &UpdateCheckError{Code: UpdateChecksum, Detail: map[string]any{"member": name, "missing": true},
					msg: fmt.Sprintf("the update file is incomplete: %s names %s, which is not in the archive", file, name)}
			}
			if have != want {
				return &UpdateCheckError{Code: UpdateChecksum, Detail: map[string]any{"member": name},
					msg: fmt.Sprintf("the update file is damaged: %s does not match its checksum in %s", name, file)}
			}
		}
	}
	return nil
}

const (
	// a checksum file or a VERSION file larger than this is not one
	smallMember = 64 << 10
	// how much of the image's boot partition is kept to read VERSION from its FAT: the FATs, the
	// root directory and the first files lie well inside it (mkfs.fat, genimage)
	bootHead = 8 << 20
)

func verifyZip(ctx context.Context, path string, progress verifyProgress) (*updateCheck, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, damaged("the archive", err)
	}
	defer zr.Close()
	out := &updateCheck{}
	var total int64
	for _, e := range zr.File {
		total += int64(e.UncompressedSize64)
	}
	got := map[string]string{}
	sums := map[string][]byte{}
	buf := make([]byte, 1<<20)
	var done int64
	for _, e := range zr.File {
		if e.FileInfo().IsDir() {
			continue
		}
		rc, err := openMember(ctx, path, e)
		if err != nil {
			return nil, damaged(e.Name, err)
		}
		crc := crc32.NewIEEE()
		// the checksum is computed beside the inflating, not after it (sideHash): on a board
		// without SHA-2 instructions the two take about as long as each other
		h := newSideHash(ctx, e.UncompressedSize64 >= unzipFrom)
		var keep *bytes.Buffer
		isSum := strings.HasSuffix(e.Name, ".sha256") && e.UncompressedSize64 <= smallMember
		if isSum {
			keep = &bytes.Buffer{}
		}
		// an image: its first sector and the head of its boot partition are kept on the way
		var img *imageHead
		if strings.HasSuffix(strings.ToLower(e.Name), ".img") {
			img = &imageHead{}
		}
		var n int64
		for {
			if err := ctx.Err(); err != nil {
				rc.Close()
				h.sum()
				return nil, err
			}
			k, rerr := rc.Read(buf)
			if k > 0 {
				h.write(buf[:k])
				crc.Write(buf[:k])
				if keep != nil {
					keep.Write(buf[:k])
				}
				if img != nil {
					img.feed(n, buf[:k])
				}
				n += int64(k)
				done += int64(k)
				if progress != nil {
					progress(done, total)
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				rc.Close()
				h.sum()
				return nil, damaged(e.Name, rerr) // a CRC-32 that does not match ends here too
			}
		}
		cerr := rc.Close()
		digest := h.sum()
		if cerr != nil {
			return nil, damaged(e.Name, cerr)
		}
		if n != int64(e.UncompressedSize64) {
			return nil, damaged(e.Name, fmt.Errorf("%d bytes, the archive says %d", n, e.UncompressedSize64))
		}
		// the zip reader compares the CRC-32 itself; a member the system's unzip inflated is
		// compared here, whatever that program does about it
		if crc.Sum32() != e.CRC32 {
			return nil, damaged(e.Name, zip.ErrChecksum)
		}
		if digest == "" {
			// the system's sha256sum failed: not a verdict on the file
			return nil, fmt.Errorf("the checksum of %s could not be computed", e.Name)
		}
		// the recovery unpacks with the paths dropped (the release zips have none)
		got[filepath.Base(e.Name)] = digest
		if isSum {
			sums[e.Name] = keep.Bytes()
		}
		if img != nil && out.Image == nil {
			out.Image, out.BootSize = img.info()
		}
		out.Members++
		out.Bytes += n
	}
	if err := checkSums(sums, got); err != nil {
		return nil, err
	}
	return out, nil
}

func verifyTar(ctx context.Context, path string, progress verifyProgress) (*updateCheck, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, damaged("the archive", err)
	}
	defer f.Close()
	st, _ := f.Stat()
	head := make([]byte, 2)
	if _, err := io.ReadFull(f, head); err != nil {
		return nil, damaged("the archive", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, damaged("the archive", err)
	}
	// the progress of a tar is the compressed file's: its unpacked size is not known before the end
	in := &countReader{r: f}
	var rd io.Reader = in
	if head[0] == 0x1f && head[1] == 0x8b {
		gz, err := gzip.NewReader(in)
		if err != nil {
			return nil, damaged("the archive", err)
		}
		defer gz.Close()
		rd = gz
	}
	out := &updateCheck{}
	got := map[string]string{}
	sums := map[string][]byte{}
	buf := make([]byte, 1<<20)
	tr := tar.NewReader(rd)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, damaged("the archive", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(h.Name)), "./")
		sum := sha256.New()
		var keep *bytes.Buffer
		isSum := strings.HasSuffix(name, ".sha256") && h.Size <= smallMember
		if isSum {
			keep = &bytes.Buffer{}
		}
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			k, rerr := tr.Read(buf)
			if k > 0 {
				sum.Write(buf[:k])
				if keep != nil {
					keep.Write(buf[:k])
				}
				out.Bytes += int64(k)
				if progress != nil && st != nil {
					progress(in.n, st.Size())
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return nil, damaged(name, rerr)
			}
		}
		got[name] = hex.EncodeToString(sum.Sum(nil))
		if isSum {
			sums[name] = keep.Bytes()
		}
		out.Members++
	}
	// gzip's own checksum and length come with its end: read what follows the tar's end mark
	if _, err := io.Copy(io.Discard, rd); err != nil {
		return nil, damaged("the archive", err)
	}
	if err := checkSums(sums, got); err != nil {
		return nil, err
	}
	return out, nil
}

// A large member is inflated by the system's unzip where there is one: Go's inflate does 16 MB/s
// on a Raspberry Pi 3, busybox's 40 (measured on the 2.4 GB image of a release, 2026-12-02), and
// the check is as long as the inflating. The bytes come through a pipe and are counted, hashed
// and CRC-checked here as those of Go's own reader are; a member whose name is not plain (unzip
// reads its argument as a pattern), a small one, one that is not deflated, and every member on a
// system without unzip, is read by Go.
var (
	// unzipProgram is looked up in PATH; "" switches the external inflate off (a test does).
	unzipProgram = "unzip"
	// unzipFrom is the size from which a member is worth a process of its own.
	unzipFrom uint64 = 64 << 20
)

func openMember(ctx context.Context, path string, e *zip.File) (io.ReadCloser, error) {
	if unzipProgram != "" && e.Method == zip.Deflate && e.UncompressedSize64 >= unzipFrom && streamMemberRe.MatchString(e.Name) {
		if bin, err := exec.LookPath(unzipProgram); err == nil {
			cmd := exec.CommandContext(ctx, bin, "-p", path, e.Name)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.StdoutPipe()
			if err == nil && cmd.Start() == nil {
				return &unzipReader{ReadCloser: out, cmd: cmd, stderr: &stderr}, nil
			}
		}
	}
	return e.Open()
}

// unzipReader is the output of a running unzip -p; Close ends the process and reports how it ended.
type unzipReader struct {
	io.ReadCloser
	cmd    *exec.Cmd
	stderr *bytes.Buffer
	eof    bool
}

func (u *unzipReader) Read(p []byte) (int, error) {
	n, err := u.ReadCloser.Read(p)
	if err == io.EOF {
		u.eof = true
	}
	return n, err
}

func (u *unzipReader) Close() error {
	if !u.eof {
		// the reader gave up before the end: the process has nobody to write to
		_ = u.cmd.Process.Kill()
	}
	_ = u.ReadCloser.Close()
	err := u.cmd.Wait()
	if err != nil && u.eof {
		msg, _, _ := strings.Cut(strings.TrimSpace(u.stderr.String()), "\n")
		return fmt.Errorf("unzip: %v %s", err, msg)
	}
	return nil
}

// sideHash computes a SHA-256 beside the reading: write hands it a copy of the bytes and returns,
// sum waits for the digest. One at a time; sum must be called, also on an error (it ends the
// goroutine and the process).
//
// For a large member the hashing is the system's sha256sum where there is one: on a board
// without SHA-2 instructions Go's SHA-256 does about 21 MB/s (a Raspberry Pi 3, measured
// 2026-12-02), busybox's 80, and after the inflating it was what the check waited for. The bytes
// go to its stdin; what it prints is the digest. Without the program, or when it fails, the
// digest is Go's - both are computed over the same bytes, and Go's is the one that counts then.
type sideHash struct {
	in   chan []byte
	out  chan string
	free chan []byte
}

// sha256Program is looked up in PATH; "" switches the external hashing off (a test does).
var sha256Program = "sha256sum"

func newSideHash(ctx context.Context, large bool) *sideHash {
	h := &sideHash{in: make(chan []byte, 4), out: make(chan string, 1), free: make(chan []byte, 6)}
	var cmd *exec.Cmd
	var stdin io.WriteCloser
	var stdout bytes.Buffer
	if large && sha256Program != "" {
		if bin, err := exec.LookPath(sha256Program); err == nil {
			c := exec.CommandContext(ctx, bin)
			c.Stdout = &stdout
			if w, err := c.StdinPipe(); err == nil && c.Start() == nil {
				cmd, stdin = c, w
			}
		}
	}
	go func() {
		// Go's own digest only when no program computes it: the two would share one core
		var sum hash.Hash
		if cmd == nil {
			sum = sha256.New()
		}
		failed := false
		for b := range h.in {
			switch {
			case cmd == nil:
				sum.Write(b)
			case !failed:
				if _, err := stdin.Write(b); err != nil {
					failed = true
				}
			}
			select {
			case h.free <- b[:cap(b)]:
			default:
			}
		}
		if cmd == nil {
			h.out <- hex.EncodeToString(sum.Sum(nil))
			return
		}
		_ = stdin.Close()
		err := cmd.Wait()
		digest := ""
		if f := strings.Fields(stdout.String()); len(f) > 0 {
			digest = strings.ToLower(f[0])
		}
		if failed || err != nil || !sha256Re.MatchString(digest) {
			// no digest: the caller says that the check could not be done
			digest = ""
		}
		h.out <- digest
	}()
	return h
}

func (h *sideHash) write(p []byte) {
	var b []byte
	select {
	case b = <-h.free:
	default:
	}
	if cap(b) < len(p) {
		b = make([]byte, len(p))
	}
	b = b[:len(p)]
	copy(b, p)
	h.in <- b
}

func (h *sideHash) sum() string {
	close(h.in)
	return <-h.out
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// imageHead collects, from an image that is read front to back, its first sector and the first
// bootHead bytes of its first partition.
type imageHead struct {
	mbr       []byte
	bootStart int64
	bootSize  int64
	boot      []byte
	noTable   bool
}

func (m *imageHead) feed(off int64, b []byte) {
	if len(m.mbr) < 512 {
		// the first sector arrives first
		m.mbr = append(m.mbr, b[:min(len(b), 512-len(m.mbr))]...)
		if len(m.mbr) < 512 {
			return
		}
		if m.mbr[510] != 0x55 || m.mbr[511] != 0xAA {
			m.noTable = true
			return
		}
		_, m.bootStart, m.bootSize = mbrPart(m.mbr, 1)
		if m.bootStart <= 0 || m.bootSize <= 0 {
			m.noTable = true
		}
	}
	if m.noTable {
		return
	}
	want := min(m.bootSize, bootHead)
	// the part of b that lies in [bootStart, bootStart+want)
	lo, hi := max(off, m.bootStart), min(off+int64(len(b)), m.bootStart+want)
	if lo < hi && int64(len(m.boot)) == lo-m.bootStart {
		m.boot = append(m.boot, b[lo-off:hi-off]...)
	}
}

// info is the VERSION file of the image's boot partition, nil when it cannot be read, and the
// partition's size.
func (m *imageHead) info() (*ImageInfo, int64) {
	if m.noTable || len(m.mbr) < 512 {
		return nil, 0
	}
	body := fatRootFile(m.boot, "VERSION")
	if body == nil {
		return nil, m.bootSize
	}
	info := &ImageInfo{}
	for _, line := range strings.Split(string(body), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "VERSION":
			info.Version = v
		case "LITE":
			info.Lite = v
		case "PRODUCT":
			info.Product = v
		case "PLATFORM":
			info.Platform = v
		}
	}
	if info.Platform == "" && info.Version == "" {
		return nil, m.bootSize
	}
	return info, m.bootSize
}

// fatRootFile reads a file of at most smallMember bytes from the root directory of a FAT12/16/32
// filesystem of which only the head is there. name is its 8.3 name without a dot ("VERSION").
// nil when the filesystem is not FAT, the file is not in the root directory, or it lies outside
// the head: the caller then knows nothing, which is not an error.
func fatRootFile(fs []byte, name string) []byte {
	if len(fs) < 512 || fs[510] != 0x55 || fs[511] != 0xAA {
		return nil
	}
	le16 := func(o int) int64 { return int64(binary.LittleEndian.Uint16(fs[o:])) }
	le32 := func(o int) int64 { return int64(binary.LittleEndian.Uint32(fs[o:])) }
	bps, spc, rsvd, nfat, rootEnt := le16(11), int64(fs[13]), le16(14), int64(fs[16]), le16(17)
	fatSz := le16(22)
	fat32 := fatSz == 0
	if fat32 {
		fatSz = le32(36)
	}
	if bps < 512 || bps > 4096 || bps&(bps-1) != 0 || spc == 0 || spc&(spc-1) != 0 || nfat == 0 || nfat > 4 || fatSz == 0 || rsvd == 0 {
		return nil
	}
	rootSecs := (rootEnt*32 + bps - 1) / bps
	firstData := (rsvd + nfat*fatSz + rootSecs) * bps
	cluster := spc * bps
	at := func(off, n int64) []byte {
		if off < 0 || n < 0 || off+n > int64(len(fs)) {
			return nil
		}
		return fs[off : off+n]
	}
	clusterAt := func(c int64) []byte {
		if c < 2 {
			return nil
		}
		return at(firstData+(c-2)*cluster, cluster)
	}
	// the next cluster of a chain, 0 at its end or when the FAT is outside the head
	next := func(c int64) int64 {
		fat := rsvd * bps
		switch {
		case fat32:
			e := at(fat+c*4, 4)
			if e == nil {
				return 0
			}
			if n := int64(binary.LittleEndian.Uint32(e) & 0x0FFFFFFF); n >= 2 && n < 0x0FFFFFF8 {
				return n
			}
		default:
			// FAT16 (FAT12 volumes are far smaller than a boot partition; their chains are not followed)
			e := at(fat+c*2, 2)
			if e == nil {
				return 0
			}
			if n := int64(binary.LittleEndian.Uint16(e)); n >= 2 && n < 0xFFF8 {
				return n
			}
		}
		return 0
	}
	// the root directory: a fixed region (FAT12/16) or a cluster chain (FAT32)
	var dir []byte
	if fat32 {
		for c, hops := le32(44), 0; c >= 2 && hops < 64; c, hops = next(c), hops+1 {
			b := clusterAt(c)
			if b == nil {
				break
			}
			dir = append(dir, b...)
		}
	} else {
		dir = at((rsvd+nfat*fatSz)*bps, rootEnt*32)
	}
	want := []byte(fmt.Sprintf("%-11s", name))
	for o := 0; o+32 <= len(dir); o += 32 {
		e := dir[o : o+32]
		if e[0] == 0 {
			break // the end of the directory
		}
		if e[0] == 0xE5 || e[11]&0x0F == 0x0F || e[11]&0x18 != 0 {
			continue // deleted, a long-name entry, a volume label or a directory
		}
		if !bytes.Equal(e[:11], want) {
			continue
		}
		size := int64(binary.LittleEndian.Uint32(e[28:]))
		c := int64(binary.LittleEndian.Uint16(e[26:]))
		if fat32 {
			c |= int64(binary.LittleEndian.Uint16(e[20:])) << 16
		}
		if size == 0 || size > smallMember {
			return nil
		}
		var body []byte
		for hops := 0; c >= 2 && int64(len(body)) < size && hops < 64; c, hops = next(c), hops+1 {
			b := clusterAt(c)
			if b == nil {
				return nil
			}
			body = append(body, b...)
		}
		if int64(len(body)) < size {
			return nil
		}
		return body[:size]
	}
	return nil
}

// VerifyProgress is told how far the check of a staged update has read: done of total bytes.
type VerifyProgress = func(done, total int64)

// checkedUpdate is the check of the staged file: the one kept from its staging when the file is
// still the same, a new one otherwise (occulited restarted since, or the file was put there by
// another hand).
func (r Root) checkedUpdate(ctx context.Context, path string) (*updateCheck, error) {
	if c := recalledCheck(path); c != nil {
		return c, nil
	}
	kind, err := detectUpdateKind(path)
	var ce *UpdateCheckError
	if errors.As(err, &ce) {
		return nil, err
	}
	if err != nil {
		return nil, &UpdateCheckError{Code: UpdateDamaged, Detail: map[string]any{"member": "the archive"}, msg: "the staged update is not a firmware file: " + err.Error()}
	}
	c, err := verifyUpdate(ctx, path, filepath.Join(updateDir, filepath.Base(path)), kind, "", nil)
	if err != nil {
		return nil, err
	}
	rememberCheck(path, c)
	return c, nil
}

// fitsSystem holds what the image says about itself against this system: the PLATFORM the
// recovery compares, and the boot partition's size, which it writes as it is. What is unknown on
// either side is not refused - the recovery checks again.
func (r Root) fitsSystem(c *updateCheck) error {
	if c == nil {
		return nil
	}
	running := r.ReadVersion()
	if c.Image != nil && c.Image.Platform != "" && running.Platform != "" && c.Image.Platform != running.Platform {
		return &UpdateCheckError{Code: UpdatePlatform, Detail: map[string]any{"image": c.Image.Platform, "system": running.Platform},
			msg: fmt.Sprintf("the update is for another hardware: its image says %q, this system is %q - the recovery would refuse it", c.Image.Platform, running.Platform)}
	}
	if have := r.bootPartitionSize(); c.BootSize > 0 && have > 0 && c.BootSize != have {
		return &UpdateCheckError{Code: UpdateBootSize, Detail: map[string]any{"image": c.BootSize, "system": have},
			msg: fmt.Sprintf("the update's boot partition has %d MB, this system's has %d MB - the recovery writes it as it is and would refuse it", c.BootSize>>20, have>>20)}
	}
	return nil
}

// bootPartitionSize is the size in bytes of the partition mounted at /boot, 0 when it cannot be
// told (a container, a test).
func (r Root) bootPartitionSize() int64 {
	mounts, err := os.ReadFile(r.join("/proc/mounts"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(mounts), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[1] != "/boot" || !strings.HasPrefix(f[0], "/dev/") {
			continue
		}
		dev := strings.TrimPrefix(f[0], "/dev/")
		if dev == "" || strings.ContainsAny(dev, "/.") {
			return 0
		}
		b, err := os.ReadFile(r.join("/sys/class/block/" + dev + "/size"))
		if err != nil {
			return 0
		}
		var sectors int64
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &sectors); err != nil || sectors <= 0 {
			return 0
		}
		return sectors * 512
	}
	return 0
}
