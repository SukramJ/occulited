// Package devicedata is an addon's device data (occulited task 200): the device descriptions rfd
// reads from /firmware/rftypes, the device pictures the CCU's URLs serve from
// /www/config/img/devices/{50,250}, and the device database entries (DEVDB) that name a type's
// pictures. An addon declares them in its manifest's devices block, as paths from the package root.
// The install takes them out of the package archive before any of the package's code runs
// (ExtractArchive) into a staging directory of a fixed layout; the privilege helper reads them from
// there (Load), checks them here, and places root's copies.
//
// The package is pure: the archive reader, the reading from an os.Root, parsing, the checks, and the
// fragment's text. Where the files go and the record of what was placed are the helper's.
package devicedata

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/hobbyquaker/occulited/internal/devimg"
)

// noFollow: a name that became a link between the listing and the open is refused, not followed.
const noFollow = syscall.O_NOFOLLOW

// Spec is what a manifest's devices block declares: paths from the package root, each optional.
type Spec struct {
	// RFTypes is a directory of device description files (*.xml) for rfd.
	RFTypes string
	// Images is a directory with the pictures in 50/ and 250/ (*.png), as the CCU's
	// /config/img/devices has them.
	Images string
	// DevDB is a file of DEVDB.tcl's shape: `array set DEV_PATHS {<type> {{50 <path>} {250 <path>}} …}`.
	DevDB string
}

// The staging layout ExtractArchive writes and Load reads: whatever the package's paths, the
// staging directory holds rftypes/<name>.xml, img/50/<name>.png, img/250/<name>.png and devdb.tcl.
const (
	StagedRFTypes = "rftypes"
	StagedImages  = "img"
	StagedDevDB   = "devdb.tcl"
)

// The limits: what a device addon needs with room to spare (the HB set of OpenCCU-Base#414 is 87
// descriptions of 7 kB to 160 kB, 136 pictures, 86 entries), and nothing that fills the userfs.
const (
	MaxDescriptionBytes = 2 << 20
	MaxPictureBytes     = 1 << 20
	MaxDevDBBytes       = 1 << 20
	MaxFiles            = 2048
	MaxTotalBytes       = 64 << 20
)

// PictureSizes are the picture directories, by their name under /config/img/devices.
var PictureSizes = []string{"50", "250"}

var (
	descriptionNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,120}\.xml$`)
	pictureNameRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,120}\.png$`)
	typeRe            = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.+-]{0,63}$`)
	picturePathRe     = regexp.MustCompile(`^/config/img/devices/(50|250)/([A-Za-z0-9][A-Za-z0-9_.-]{0,120}\.png)$`)
)

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// Description is one device description file.
type Description struct {
	Name string
	Data []byte
	// Types are the type ids it supports (supported_types/type/@id), Models the model ids
	// (the type's parameter at index 10.0, size 2.0: its const_value, lower-case).
	Types  []string
	Models []string
}

// Picture is one device picture.
type Picture struct {
	Size string // "50" or "250"
	Name string
	Data []byte
}

// Entry is one device database entry: a type and its pictures, size -> URL path.
type Entry struct {
	Type  string
	Paths map[string]string
}

// Set is an addon's device data as read and checked.
type Set struct {
	Descriptions []Description
	Pictures     []Picture
	Entries      []Entry
}

// Empty says whether the set holds nothing.
func (s *Set) Empty() bool {
	return s == nil || len(s.Descriptions)+len(s.Pictures)+len(s.Entries) == 0
}

// Load reads a staging directory of ExtractArchive's layout and checks every file's shape. A part
// that is not there was not declared; entries that are not regular files - links included - are
// refused, never followed.
func Load(staged *os.Root) (*Set, error) {
	s := &Set{}
	l := &loader{tree: staged}
	if _, err := staged.Lstat(StagedRFTypes); err == nil {
		files, err := l.dir(StagedRFTypes, descriptionNameRe, MaxDescriptionBytes, "devices.rftypes")
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			types, models, err := ParseDescription(f.name, f.data)
			if err != nil {
				return nil, err
			}
			s.Descriptions = append(s.Descriptions, Description{Name: f.name, Data: f.data, Types: types, Models: models})
		}
	}
	for _, size := range PictureSizes {
		sub := path.Join(StagedImages, size)
		if _, err := staged.Lstat(sub); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		files, err := l.dir(sub, pictureNameRe, MaxPictureBytes, "devices.images")
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if !bytes.HasPrefix(f.data, pngMagic) {
				return nil, fmt.Errorf("devices.images: %s/%s is not a PNG picture", size, f.name)
			}
			s.Pictures = append(s.Pictures, Picture{Size: size, Name: f.name, Data: f.data})
		}
	}
	if fi, err := staged.Lstat(StagedDevDB); err == nil {
		if !fi.Mode().IsRegular() {
			return nil, errors.New("devices.devdb is not a regular file (a link is not followed)")
		}
		f, err := staged.OpenFile(StagedDevDB, os.O_RDONLY|noFollow, 0)
		if err != nil {
			return nil, fmt.Errorf("devices.devdb: %w", err)
		}
		b, err := io.ReadAll(io.LimitReader(f, MaxDevDBBytes+1))
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("devices.devdb: %w", err)
		}
		if len(b) > MaxDevDBBytes {
			return nil, fmt.Errorf("devices.devdb is larger than %d bytes", MaxDevDBBytes)
		}
		if s.Entries, err = ParseDevDB(b); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// ParseDevDB reads a fragment of DEVDB.tcl's shape: its DEV_PATHS, each type of a device type's
// shape, each path /config/img/devices/<size>/<name>.png of the size 50 or 250. Anything else in the
// file (DEV_LIST, DEV_DESCRIPTION, highlights) is not the system's and ignored; nothing is evaluated.
// A file whose DEV_PATHS names no type is refused: it is not what devices.devdb is for.
func ParseDevDB(b []byte) ([]Entry, error) {
	all := devimg.ParseAll(string(b))
	if len(all) == 0 {
		return nil, errors.New("devices.devdb holds no DEV_PATHS entry (array set DEV_PATHS {<type> {{50 /config/img/devices/50/<name>.png} …}})")
	}
	types := make([]string, 0, len(all))
	for t := range all {
		types = append(types, t)
	}
	sort.Strings(types)
	var out []Entry
	for _, t := range types {
		if !typeRe.MatchString(t) {
			return nil, fmt.Errorf("devices.devdb: the type %q is not a device type's shape", t)
		}
		e := Entry{Type: t, Paths: map[string]string{}}
		for size, url := range all[t] {
			m := picturePathRe.FindStringSubmatch(url)
			if m == nil || m[1] != size {
				return nil, fmt.Errorf("devices.devdb: %s: the picture %q of size %s is not /config/img/devices/%s/<name>.png", t, url, size, size)
			}
			e.Paths[size] = url
		}
		out = append(out, e)
	}
	return out, nil
}

// ExtractArchive takes the declared device data out of a package archive (tar, gzip-compressed or
// not) into dst in the staging layout: the direct entries of spec.RFTypes, of spec.Images/50 and
// spec.Images/250, and the file spec.DevDB. A declared part the archive does not hold, an entry
// there that is not a regular file or a directory (a link), a name the system does not take, a file
// over its limit - each is an error, and dst may then hold part of the set (the caller removes it).
// Entries further down a declared directory are not taken. It answers how many files it wrote.
func ExtractArchive(archive string, spec Spec, dst string) (int, error) {
	type part struct {
		key, dir, staged string
		re               *regexp.Regexp
		max              int64
	}
	var parts []part
	if spec.RFTypes != "" {
		parts = append(parts, part{"devices.rftypes", spec.RFTypes, StagedRFTypes, descriptionNameRe, MaxDescriptionBytes})
	}
	if spec.Images != "" {
		for _, size := range PictureSizes {
			parts = append(parts, part{"devices.images", path.Join(spec.Images, size), path.Join(StagedImages, size), pictureNameRe, MaxPictureBytes})
		}
	}
	for _, p := range []string{spec.RFTypes, spec.Images, spec.DevDB} {
		if p != "" && cleanRel(p) == "" {
			return 0, fmt.Errorf("devices: %q is not a path inside the package", p)
		}
	}
	f, err := os.Open(archive)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	var tr *tar.Reader
	if head, _ := br.Peek(2); len(head) == 2 && head[0] == 0x1f && head[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return 0, err
		}
		defer gz.Close()
		tr = tar.NewReader(gz)
	} else {
		tr = tar.NewReader(br)
	}
	n := 0
	var total int64
	found := map[string]bool{}
	write := func(rel string, r io.Reader, size, max int64, key string) error {
		if size > max {
			return fmt.Errorf("%s: %s is larger than %d bytes", key, rel, max)
		}
		if n++; n > MaxFiles {
			return fmt.Errorf("devices: more than %d files", MaxFiles)
		}
		if total += size; total > MaxTotalBytes {
			return fmt.Errorf("devices: more than %d bytes", MaxTotalBytes)
		}
		target := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollow, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, io.LimitReader(r, max))
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return n, err
		}
		name := cleanRel(strings.TrimPrefix(h.Name, "./"))
		if name == "" {
			continue
		}
		if spec.DevDB != "" && name == spec.DevDB {
			if h.Typeflag != tar.TypeReg {
				return n, fmt.Errorf("devices.devdb %s is not a regular file in the package", name)
			}
			found["devdb"] = true
			if err := write(StagedDevDB, tr, h.Size, MaxDevDBBytes, "devices.devdb"); err != nil {
				return n, err
			}
			continue
		}
		for _, p := range parts {
			if name == p.dir {
				found[p.dir] = true
				if h.Typeflag != tar.TypeDir {
					return n, fmt.Errorf("%s: %s is not a directory in the package", p.key, name)
				}
				break
			}
			if path.Dir(name) != p.dir {
				continue
			}
			found[p.dir] = true
			base := path.Base(name)
			if h.Typeflag == tar.TypeDir {
				if p.staged == StagedRFTypes || !slices.Contains(PictureSizes, base) {
					return n, fmt.Errorf("%s: %s is a directory; the system takes only files there", p.key, name)
				}
				break
			}
			if h.Typeflag != tar.TypeReg {
				return n, fmt.Errorf("%s: %s is not a regular file in the package (a link is not followed)", p.key, name)
			}
			if !p.re.MatchString(base) {
				return n, fmt.Errorf("%s: %s: not a file name the system takes here (%s)", p.key, name, p.re.String())
			}
			if err := write(path.Join(p.staged, base), tr, h.Size, p.max, p.key); err != nil {
				return n, err
			}
			break
		}
	}
	if spec.RFTypes != "" && !found[spec.RFTypes] {
		return n, fmt.Errorf("devices.rftypes %q is not in the package", spec.RFTypes)
	}
	if spec.Images != "" && !found[path.Join(spec.Images, "50")] && !found[path.Join(spec.Images, "250")] {
		return n, fmt.Errorf("devices.images %q holds neither 50/ nor 250/ in the package", spec.Images)
	}
	if spec.DevDB != "" && !found["devdb"] {
		return n, fmt.Errorf("devices.devdb %q is not in the package", spec.DevDB)
	}
	return n, nil
}

// cleanRel is p when it is a clean relative path without a ".." segment, else "".
func cleanRel(p string) string {
	p = strings.TrimSuffix(p, "/")
	if p == "" || p == "." || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || path.Clean(p) != p {
		return ""
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return ""
		}
	}
	return p
}

type file struct {
	name string
	data []byte
}

type loader struct {
	tree  *os.Root
	files int
	total int64
}

// dir reads every entry of one directory of the tree: each a regular file whose name matches re,
// at most max bytes; the loader's count and total across all directories.
func (l *loader) dir(rel string, re *regexp.Regexp, max int64, key string) ([]file, error) {
	fi, err := l.tree.Lstat(rel)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", key, rel, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s %q is not a directory (a link is not followed)", key, rel)
	}
	d, err := l.tree.Open(rel)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", key, rel, err)
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", key, rel, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var out []file
	for _, e := range entries {
		name := e.Name()
		p := path.Join(rel, name)
		if !re.MatchString(name) {
			return nil, fmt.Errorf("%s: %s: not a file name the system takes here (%s)", key, p, re.String())
		}
		if !e.Type().IsRegular() {
			return nil, fmt.Errorf("%s: %s is not a regular file (a link is not followed)", key, p)
		}
		if l.files++; l.files > MaxFiles {
			return nil, fmt.Errorf("devices: more than %d files", MaxFiles)
		}
		f, err := l.tree.OpenFile(p, os.O_RDONLY|noFollow, 0)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", key, p, err)
		}
		if st, serr := f.Stat(); serr != nil || !st.Mode().IsRegular() {
			f.Close()
			return nil, fmt.Errorf("%s: %s is not a regular file", key, p)
		}
		b, err := io.ReadAll(io.LimitReader(f, max+1))
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", key, p, err)
		}
		if int64(len(b)) > max {
			return nil, fmt.Errorf("%s: %s is larger than %d bytes", key, p, max)
		}
		if l.total += int64(len(b)); l.total > MaxTotalBytes {
			return nil, fmt.Errorf("devices: more than %d bytes", MaxTotalBytes)
		}
		out = append(out, file{name: name, data: b})
	}
	return out, nil
}

// ParseDescription checks that b is a well-formed device description in its declared encoding
// (UTF-8 or ISO-8859-1, as rfd's files are) with a <device> root and at least one supported type,
// and answers the type ids and model ids. Only the head up to </supported_types> is needed for
// the ids, but the whole document is read so a broken tail is found before rfd meets it.
func ParseDescription(name string, b []byte) (types, models []string, err error) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.CharsetReader = charsetReader
	dec.Strict = true
	depth := 0
	var stack []string
	inType := false
	sawRoot := false
	for {
		tok, terr := dec.Token()
		if errors.Is(terr, io.EOF) {
			break
		}
		if terr != nil {
			return nil, nil, fmt.Errorf("devices.rftypes: %s is not well-formed XML: %v", name, terr)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				if sawRoot {
					return nil, nil, fmt.Errorf("devices.rftypes: %s has more than one root element", name)
				}
				sawRoot = true
				if t.Name.Local != "device" {
					return nil, nil, fmt.Errorf("devices.rftypes: %s is not a device description (root <%s>, not <device>)", name, t.Name.Local)
				}
			}
			depth++
			stack = append(stack, t.Name.Local)
			switch {
			case depth == 3 && t.Name.Local == "type" && stack[1] == "supported_types":
				inType = true
				id := attr(t, "id")
				if id == "" {
					return nil, nil, fmt.Errorf("devices.rftypes: %s has a supported type without an id", name)
				}
				if !slices.Contains(types, id) {
					types = append(types, id)
				}
			case inType && depth == 4 && t.Name.Local == "parameter" && attr(t, "index") == "10.0" && attr(t, "size") == "2.0":
				if v := strings.ToLower(strings.TrimSpace(attr(t, "const_value"))); v != "" && !slices.Contains(models, v) {
					models = append(models, v)
				}
			}
		case xml.EndElement:
			if depth == 3 && inType {
				inType = false
			}
			depth--
			stack = stack[:len(stack)-1]
		}
	}
	if !sawRoot {
		return nil, nil, fmt.Errorf("devices.rftypes: %s holds no XML element", name)
	}
	if len(types) == 0 {
		return nil, nil, fmt.Errorf("devices.rftypes: %s names no supported type", name)
	}
	return types, models, nil
}

func attr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// charsetReader takes the two encodings device descriptions are written in.
func charsetReader(label string, in io.Reader) (io.Reader, error) {
	switch strings.ToLower(label) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return in, nil
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "iso_8859-1":
		b, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		out := make([]byte, 0, len(b))
		for _, c := range b {
			out = utf8.AppendRune(out, rune(c))
		}
		return bytes.NewReader(out), nil
	}
	return nil, fmt.Errorf("the encoding %q (UTF-8 and ISO-8859-1 are taken)", label)
}

// PictureName is the file name of a /config/img/devices/<size>/<name>.png path and its size.
func PictureName(url string) (size, name string, ok bool) {
	m := picturePathRe.FindStringSubmatch(url)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// Index is what the rest of the system's device descriptions claim: type id -> file, model id
// -> file.
type Index struct {
	Types  map[string]string
	Models map[string]string
}

// IndexDir reads the device descriptions in dir (*.xml, regular files and links, as rfd reads
// them) except those skip names, and indexes their type and model ids. A file that does not parse
// is left out: it is not this addon's to judge, and rfd skips it as well.
func IndexDir(dir string, skip func(name string) bool) Index {
	idx := Index{Types: map[string]string{}, Models: map[string]string{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return idx
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".xml") || (skip != nil && skip(name)) {
			continue
		}
		b, err := os.ReadFile(path.Join(dir, name))
		if err != nil || len(b) > 4*MaxDescriptionBytes {
			continue
		}
		types, models, err := ParseDescription(name, b)
		if err != nil {
			continue
		}
		for _, t := range types {
			if _, ok := idx.Types[t]; !ok {
				idx.Types[t] = name
			}
		}
		for _, m := range models {
			if _, ok := idx.Models[m]; !ok {
				idx.Models[m] = name
			}
		}
	}
	return idx
}

// Conflicts refuses a set whose descriptions claim a type id or a model id another description of
// the system claims: rfd would pick one of the two for a device, and a description that took a
// stock device's model id would take that device over. Within the set the same ids may repeat - a
// device's descriptions for several firmware versions share them.
func (s *Set) Conflicts(idx Index) error {
	for _, d := range s.Descriptions {
		for _, t := range d.Types {
			if other, ok := idx.Types[t]; ok {
				return fmt.Errorf("devices.rftypes: %s supports the type %q, which %s in /firmware/rftypes supports already", d.Name, t, other)
			}
		}
		for _, m := range d.Models {
			if other, ok := idx.Models[m]; ok {
				return fmt.Errorf("devices.rftypes: %s claims the model id %s, which %s in /firmware/rftypes claims already", d.Name, m, other)
			}
		}
	}
	return nil
}

// RenderDevDB is the fragment occulited's device picture lookup reads beside DEVDB.tcl: the
// entries' DEV_PATHS in DEVDB.tcl's own form, sorted, every type braced.
func RenderDevDB(entries []Entry) []byte {
	sorted := slices.Clone(entries)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Type < sorted[j].Type })
	var b strings.Builder
	b.WriteString("# written by occulited from an addon's devices block\n")
	b.WriteString("array set DEV_PATHS {\n")
	for _, e := range sorted {
		b.WriteString("{" + e.Type + "} {")
		first := true
		for _, size := range PictureSizes {
			p, ok := e.Paths[size]
			if !ok {
				continue
			}
			if !first {
				b.WriteString(" ")
			}
			first = false
			b.WriteString("{" + size + " " + p + "}")
		}
		b.WriteString("}\n")
	}
	b.WriteString("}\n")
	return []byte(b.String())
}
