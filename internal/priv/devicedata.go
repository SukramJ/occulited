package priv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/hobbyquaker/occulited/internal/addonunit"
	"github.com/hobbyquaker/occulited/internal/devicedata"
	"github.com/hobbyquaker/occulited/internal/devimg"
)

// An addon's device data (occulited task 200): the manifest's devices block declares device
// descriptions, pictures and device database entries, as paths from the package root; the install
// takes them out of the archive before the package's code runs, into a staging directory of
// devicedata's layout under the daemon's staging directory (Policy.StagingDirs). rfd reads one
// directory, /firmware/rftypes, at its start, and the CCU's picture URLs are files under
// /www/config/img/devices/{50,250}; both are the read-only image's, made writable for root at boot
// by the image's occu-extension-dirs.service (D-66; the picture directories since images after
// 2.1.0-dev.0). A confined addon can write neither, and must not: rfd runs as root and parses what
// lies there.
//
// So this is a named operation that takes the addon's id and, to place, that staging directory -
// nothing an addon can write. The helper reads the files through os.Root without following a link,
// checks them (devicedata: names, sizes, well-formed XML, PNG
// pictures, the entries' shape; no type or model id another description in /firmware/rftypes
// claims; no name that is already there and not this addon's), and only then writes root-owned
// copies - the bytes it checked. What it
// placed is recorded in DeviceDataDir/<id>.json (root's, beside the DEVDB fragment <id>.devdb.tcl);
// a removal takes exactly the recorded names, never an image file. A refused set changes nothing:
// what an earlier version of the addon placed stays.

const opAddonDeviceData = "addon-devicedata"

// DeviceDataDir holds the records and the DEVDB fragments, one pair per addon.
const DeviceDataDir = "/usr/local/etc/config/addon-devicedata"

// DeviceDataRecordSuffix and DeviceDataDevDBSuffix name an addon's two files in DeviceDataDir.
const (
	DeviceDataRecordSuffix = ".json"
	DeviceDataDevDBSuffix  = ".devdb.tcl"
)

// DeviceDataRFTypesDir is rfd's device description directory.
const DeviceDataRFTypesDir = "/firmware/rftypes"

// DeviceDataPictureDirs are the picture directories by size.
var DeviceDataPictureDirs = map[string]string{
	"50":  "/www/config/img/devices/50",
	"250": "/www/config/img/devices/250",
}

// DeviceDataExtensionState is where lite-extension-dirs keeps each directory's layers and the
// image's names (image-names), by ExtensionStateName.
const DeviceDataExtensionState = "/usr/local/etc/config/extensions"

// ExtensionStateName is the name of a writable extension directory's state directory, as
// lite-extension-dirs names it: rfd's directory keeps the base name it has had since D-66, every
// other one its path with the slashes as dashes (www-config-img-devices-50).
func ExtensionStateName(dir string) string {
	if dir == DeviceDataRFTypesDir {
		return "rftypes"
	}
	return strings.ReplaceAll(strings.TrimPrefix(dir, "/"), "/", "-")
}

// DeviceDataRecord is what the helper placed for one addon.
type DeviceDataRecord struct {
	ID string `json:"id"`
	// RFTypes are the description file names in /firmware/rftypes.
	RFTypes []string `json:"rftypes,omitempty"`
	// Pictures are the picture file names by size.
	Pictures map[string][]string `json:"pictures,omitempty"`
	// Types are the device database entries' types (the fragment's).
	Types []string `json:"types,omitempty"`
	// DeviceTypes are the type ids the descriptions support (for the Interfaces page).
	DeviceTypes []string `json:"device_types,omitempty"`
}

// DeviceDataResult is the operation's answer.
type DeviceDataResult struct {
	ID string `json:"id"`
	// Action: placed (something written or removed), kept (nothing changed), removed (the addon's
	// device data taken away), none (nothing declared, nothing placed).
	Action string `json:"action"`
	// RFTypes, Pictures and Entries count what is in place for the addon afterwards.
	RFTypes  int `json:"rftypes"`
	Pictures int `json:"pictures"`
	Entries  int `json:"entries"`
	// RFTypesChanged says that a description was written or removed: rfd reads them at its start.
	RFTypesChanged bool `json:"rftypes_changed,omitempty"`
	// Notes are what the operation left out or could not do, in words for the install's output.
	Notes []string `json:"notes,omitempty"`
}

// AddonDeviceData asks the helper to place the device data staged in src for an addon - exactly
// that set: what an earlier version placed and src no longer holds goes - or, with src "", to remove
// the addon's device data. root is the filesystem root ("/" on a box), which must be the helper's.
func (c Client) AddonDeviceData(root, id, src string) (DeviceDataResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := c.call(ctx, request{Op: opAddonDeviceData, Name: id, Path: root, Src: src})
	if err != nil {
		return DeviceDataResult{ID: id}, err
	}
	var out DeviceDataResult
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		return DeviceDataResult{ID: id}, fmt.Errorf("privilege helper: %w", err)
	}
	return out, nil
}

// doAddonDeviceData serves the operation; handled is false for any other.
func (s *Server) doAddonDeviceData(req request) (res response, handled bool) {
	if req.Op != opAddonDeviceData {
		return response{}, false
	}
	// occulited task 220: the id, the root and the staging directory, nothing else
	if !reflect.DeepEqual(req, request{Op: req.Op, Name: req.Name, Path: req.Path, Src: req.Src}) {
		s.log("helper: refused the addon device data of %s with more than its three fields", req.Name)
		return refuse("addon-devicedata takes the id, the root and the staging directory and nothing else"), true
	}
	if !addonunit.IDRe.MatchString(req.Name) {
		return refuse("addon-devicedata: not an addon id: " + req.Name), true
	}
	if filepath.Clean(req.Path) != filepath.Clean(s.Policy.Root) {
		s.log("helper: refused the addon device data of %s under %s", req.Name, req.Path)
		return refuse("addon-devicedata: the root " + req.Path), true
	}
	if req.Src != "" && (!s.Policy.stagingAllowed(req.Src) || strings.Contains(req.Src, "..")) {
		s.log("helper: refused the addon device data of %s from %s", req.Name, req.Src)
		return refuse("addon-devicedata: not a staging directory: " + req.Src), true
	}
	r, err := s.ops().AddonDeviceData(filepath.Clean(req.Path), req.Name, req.Src)
	if err != nil {
		return response{Error: err.Error()}, true
	}
	b, err := json.Marshal(r)
	if err != nil {
		return response{Error: err.Error()}, true
	}
	return response{OK: true, Stdout: b}, true
}

// AddonDeviceData is the operation itself (Local: the helper runs it as root; a test as itself on
// a fake tree).
func (Local) AddonDeviceData(root, id, src string) (DeviceDataResult, error) {
	if !addonunit.IDRe.MatchString(id) {
		return DeviceDataResult{ID: id}, fmt.Errorf("not an addon id: %s", id)
	}
	d := deviceDataOp{root: root, id: id}
	old := d.readRecord()
	if src == "" {
		return d.remove(old)
	}
	return d.apply(old, src)
}

type deviceDataOp struct {
	root, id string
}

func (d deviceDataOp) join(p string) string { return filepath.Join(d.root, p) }

func (d deviceDataOp) recordPath() string {
	return d.join(filepath.Join(DeviceDataDir, d.id+DeviceDataRecordSuffix))
}

func (d deviceDataOp) devdbPath() string {
	return d.join(filepath.Join(DeviceDataDir, d.id+DeviceDataDevDBSuffix))
}

// ReadDeviceDataRecord reads an addon's record below root; nil when there is none or it is not
// this addon's.
func ReadDeviceDataRecord(root, id string) *DeviceDataRecord {
	b, err := os.ReadFile(filepath.Join(root, DeviceDataDir, id+DeviceDataRecordSuffix))
	if err != nil {
		return nil
	}
	var r DeviceDataRecord
	if json.Unmarshal(b, &r) != nil || r.ID != id {
		return nil
	}
	return &r
}

func (d deviceDataOp) readRecord() *DeviceDataRecord { return ReadDeviceDataRecord(d.root, d.id) }

// mounted says whether dir is a writable extension directory now: something is mounted on it.
func (d deviceDataOp) mounted(dir string) bool {
	b, _ := os.ReadFile(d.join("/proc/self/mountinfo"))
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) >= 5 && f[4] == dir {
			return true
		}
	}
	return false
}

// imageNames are the image's own names in an extension directory (lite-extension-dirs wrote them
// before the mount hid the lower layer).
func (d deviceDataOp) imageNames(dir string) map[string]bool {
	b, _ := os.ReadFile(d.join(filepath.Join(DeviceDataExtensionState, ExtensionStateName(dir), "image-names")))
	out := map[string]bool{}
	for _, n := range strings.Split(string(b), "\n") {
		if n = strings.TrimSpace(n); n != "" {
			out[n] = true
		}
	}
	return out
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// apply places the set the manifest declares, after every check passed; on a refusal nothing changes.
func (d deviceDataOp) apply(old *DeviceDataRecord, src string) (DeviceDataResult, error) {
	res := DeviceDataResult{ID: d.id}
	if old == nil {
		old = &DeviceDataRecord{ID: d.id}
	}
	staged, err := os.OpenRoot(src)
	if err != nil {
		return res, fmt.Errorf("the staged device data: %w", err)
	}
	defer staged.Close()
	set, err := devicedata.Load(staged)
	if err != nil {
		return res, err
	}
	rfDir := d.join(DeviceDataRFTypesDir)
	if len(set.Descriptions) > 0 {
		if !d.mounted(DeviceDataRFTypesDir) {
			return res, errors.New("/firmware/rftypes is not writable on this system (occu-extension-dirs.service did not mount it): the device descriptions cannot be added")
		}
		img := d.imageNames(DeviceDataRFTypesDir)
		for _, desc := range set.Descriptions {
			if img[desc.Name] {
				return res, fmt.Errorf("devices.rftypes: %s is a file of the image's /firmware/rftypes", desc.Name)
			}
			if exists(filepath.Join(rfDir, desc.Name)) && !slices.Contains(old.RFTypes, desc.Name) {
				return res, fmt.Errorf("devices.rftypes: %s is in /firmware/rftypes already and is not this addon's (another addon's, or put there by hand)", desc.Name)
			}
		}
		idx := devicedata.IndexDir(rfDir, func(name string) bool { return slices.Contains(old.RFTypes, name) })
		if err := set.Conflicts(idx); err != nil {
			return res, err
		}
	}
	// the pictures: a size whose directory this image cannot write is left out, with a note
	pictures := map[string][]devicedata.Picture{}
	for _, p := range set.Pictures {
		pictures[p.Size] = append(pictures[p.Size], p)
	}
	writable := map[string]bool{}
	for _, size := range devicedata.PictureSizes {
		dir := DeviceDataPictureDirs[size]
		if len(pictures[size]) == 0 {
			continue
		}
		if !d.mounted(dir) {
			res.Notes = append(res.Notes, fmt.Sprintf("%d picture(s) of %s px left out: %s is not writable on this image", len(pictures[size]), size, dir))
			continue
		}
		writable[size] = true
		img := d.imageNames(dir)
		for _, p := range pictures[size] {
			if img[p.Name] {
				return res, fmt.Errorf("devices.images: %s/%s is a picture of the image", size, p.Name)
			}
			if exists(filepath.Join(d.join(dir), p.Name)) && !slices.Contains(old.Pictures[size], p.Name) {
				return res, fmt.Errorf("devices.images: %s/%s is in %s already and is not this addon's", size, p.Name, dir)
			}
		}
	}
	// the entries: no type the image's DEVDB.tcl or another addon's fragment names; a picture path
	// only to a picture that will be there (this addon's, placed, or one of the image)
	var entries []devicedata.Entry
	if len(set.Entries) > 0 {
		taken := d.devdbTypes()
		for _, e := range set.Entries {
			if who, ok := taken[e.Type]; ok {
				return res, fmt.Errorf("devices.devdb: the type %q is described by %s already", e.Type, who)
			}
			kept := devicedata.Entry{Type: e.Type, Paths: map[string]string{}}
			for size, url := range e.Paths {
				_, name, _ := devicedata.PictureName(url)
				ours := writable[size] && slices.ContainsFunc(pictures[size], func(p devicedata.Picture) bool { return p.Name == name })
				if ours || d.imageNames(DeviceDataPictureDirs[size])[name] || (!writable[size] && exists(filepath.Join(d.join(DeviceDataPictureDirs[size]), name)) && !slices.Contains(old.Pictures[size], name)) {
					kept.Paths[size] = url
				}
			}
			if len(kept.Paths) == 0 {
				res.Notes = append(res.Notes, fmt.Sprintf("the device database entry of %s left out: none of its pictures is there", e.Type))
				continue
			}
			entries = append(entries, kept)
		}
	}

	// every check passed: record the union first, so a write that breaks off leaves nothing the
	// next removal would not find, then write, then record what is there
	next := &DeviceDataRecord{ID: d.id, Pictures: map[string][]string{}}
	for _, desc := range set.Descriptions {
		next.RFTypes = append(next.RFTypes, desc.Name)
		for _, t := range desc.Types {
			if !slices.Contains(next.DeviceTypes, t) {
				next.DeviceTypes = append(next.DeviceTypes, t)
			}
		}
	}
	for size := range writable {
		for _, p := range pictures[size] {
			next.Pictures[size] = append(next.Pictures[size], p.Name)
		}
	}
	for _, e := range entries {
		next.Types = append(next.Types, e.Type)
	}
	sort.Strings(next.DeviceTypes)
	if err := d.writeRecord(union(old, next)); err != nil {
		return res, err
	}
	changed := false
	for _, desc := range set.Descriptions {
		w, err := writeIfChanged(filepath.Join(rfDir, desc.Name), desc.Data)
		if err != nil {
			return res, err
		}
		if w {
			changed, res.RFTypesChanged = true, true
		}
	}
	for size := range writable {
		for _, p := range pictures[size] {
			w, err := writeIfChanged(filepath.Join(d.join(DeviceDataPictureDirs[size]), p.Name), p.Data)
			if err != nil {
				return res, err
			}
			changed = changed || w
		}
	}
	// what the version before placed and this one no longer brings
	gone, notes := d.removeNames(DeviceDataRFTypesDir, without(old.RFTypes, next.RFTypes))
	res.Notes = append(res.Notes, notes...)
	if gone > 0 {
		changed, res.RFTypesChanged = true, true
	}
	for _, size := range devicedata.PictureSizes {
		g, notes := d.removeNames(DeviceDataPictureDirs[size], without(old.Pictures[size], next.Pictures[size]))
		res.Notes = append(res.Notes, notes...)
		changed = changed || g > 0
	}
	if len(entries) > 0 {
		w, err := writeIfChanged(d.devdbPath(), devicedata.RenderDevDB(entries))
		if err != nil {
			return res, err
		}
		changed = changed || w
	} else if exists(d.devdbPath()) {
		if err := os.Remove(d.devdbPath()); err != nil {
			return res, err
		}
		changed = true
	}
	if len(next.Pictures) == 0 {
		next.Pictures = nil
	}
	if err := d.writeRecord(next); err != nil {
		return res, err
	}
	res.RFTypes, res.Entries = len(next.RFTypes), len(next.Types)
	for _, n := range next.Pictures {
		res.Pictures += len(n)
	}
	res.Action = "kept"
	if changed {
		res.Action = "placed"
	}
	if set.Empty() && len(old.RFTypes)+len(old.Types) == 0 && len(old.Pictures) == 0 {
		res.Action = "none"
	}
	return res, nil
}

// remove takes away what the record names, and the record.
func (d deviceDataOp) remove(old *DeviceDataRecord) (DeviceDataResult, error) {
	res := DeviceDataResult{ID: d.id, Action: "none"}
	if old == nil && !exists(d.devdbPath()) {
		return res, nil
	}
	if old != nil {
		gone, notes := d.removeNames(DeviceDataRFTypesDir, old.RFTypes)
		res.Notes = append(res.Notes, notes...)
		res.RFTypesChanged = gone > 0
		for _, size := range devicedata.PictureSizes {
			_, notes := d.removeNames(DeviceDataPictureDirs[size], old.Pictures[size])
			res.Notes = append(res.Notes, notes...)
		}
	}
	for _, p := range []string{d.devdbPath(), d.recordPath()} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return res, err
		}
	}
	res.Action = "removed"
	return res, nil
}

// removeNames removes names from an extension directory - never one the image has (a later image
// may have brought a file of the same name; removing it through the mount would hide the image's).
func (d deviceDataOp) removeNames(dir string, names []string) (int, []string) {
	if len(names) == 0 {
		return 0, nil
	}
	img := d.imageNames(dir)
	n := 0
	var notes []string
	for _, name := range names {
		if strings.ContainsRune(name, '/') || name == "" || name == "." || name == ".." {
			continue
		}
		if img[name] {
			notes = append(notes, fmt.Sprintf("%s/%s left: the image has a file of that name now (the reset of the device descriptions puts the image's back)", dir, name))
			continue
		}
		err := os.Remove(filepath.Join(d.join(dir), name))
		switch {
		case err == nil:
			n++
		case errors.Is(err, fs.ErrNotExist):
		default:
			notes = append(notes, fmt.Sprintf("%s/%s not removed: %v", dir, name, err))
		}
	}
	return n, notes
}

// devdbTypes are the types the image's DEVDB.tcl and the other addons' fragments describe.
func (d deviceDataOp) devdbTypes() map[string]string {
	out := map[string]string{}
	if b, err := os.ReadFile(d.join(devimg.DefaultPath)); err == nil {
		for t := range devimg.Parse(string(b)) {
			out[t] = "the image's DEVDB.tcl"
		}
	}
	entries, _ := os.ReadDir(d.join(DeviceDataDir))
	for _, e := range entries {
		other, ok := strings.CutSuffix(e.Name(), DeviceDataDevDBSuffix)
		if !ok || other == d.id {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(d.join(DeviceDataDir), e.Name())); err == nil {
			for t := range devimg.Parse(string(b)) {
				if _, seen := out[t]; !seen {
					out[t] = "the addon " + other
				}
			}
		}
	}
	return out
}

func (d deviceDataOp) writeRecord(r *DeviceDataRecord) error {
	dir := d.join(DeviceDataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	_, err = writeIfChanged(d.recordPath(), append(b, '\n'))
	return err
}

// writeIfChanged writes data to path as a 0644 file through a temporary file and a rename in the
// same directory (the rename replaces a link of that name, it never follows one); an unchanged
// regular file is left. It says whether it wrote.
func writeIfChanged(path string, data []byte) (bool, error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm() == 0o644 {
		if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, data) {
			return false, nil
		}
	}
	tmp := filepath.Join(filepath.Dir(path), ".occulite-"+filepath.Base(path)+".tmp")
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return false, err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return false, err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		os.Remove(tmp)
		return false, err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, nil
}

func without(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

func union(a, b *DeviceDataRecord) *DeviceDataRecord {
	out := &DeviceDataRecord{ID: a.ID, Pictures: map[string][]string{}}
	add := func(dst []string, src ...string) []string {
		for _, s := range src {
			if !slices.Contains(dst, s) {
				dst = append(dst, s)
			}
		}
		return dst
	}
	out.RFTypes = add(add(nil, a.RFTypes...), b.RFTypes...)
	out.Types = add(add(nil, a.Types...), b.Types...)
	out.DeviceTypes = add(add(nil, a.DeviceTypes...), b.DeviceTypes...)
	for _, size := range devicedata.PictureSizes {
		if p := add(add(nil, a.Pictures[size]...), b.Pictures[size]...); len(p) > 0 {
			out.Pictures[size] = p
		}
	}
	if len(out.Pictures) == 0 {
		out.Pictures = nil
	}
	return out
}
