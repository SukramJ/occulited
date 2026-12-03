package store

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

// The delta log (occulited task 196, the maintainer 2026-11-29: "nur änderungen schreiben"; every
// mode since task 209, persistent's per-round writes included). In ram-sync the interval no longer
// commits into the bbolt file - a commit rewrites every page it
// touches, and with a few hundred series and a ring trimmed at both ends that was ~950 kB an hour on
// production for a few kilobytes of new rows. What is new goes to <file>.delta instead: one record
// per write, appended and synced, holding exactly the rows and entries the keepers handed over.
// The bbolt file itself is written whole, packed, into a new file that is renamed over the old one
// (fullWriteLocked): after an open where memory may differ from file and delta (task 208, applyLocked),
// once a week (DefaultFullEvery, counted from the time stored in the file; daily with a copy on a USB stick),
// when the delta grew past DeltaMax, and before a copy to the stick. At the open the delta is
// replayed in memory onto what the file holds, before the keepers get it.
//
// The file: the magic "OCDELTA1", the generation of the bbolt file it belongs to (8 bytes
// big-endian), then records - a 4-byte big-endian length, the CRC-32C of the payload, the payload
// (deflated). A record cut short by a power loss or one whose checksum fails ends the replay: what
// came before it stays, the rest is dropped. Every full write gives the bbolt file a new random
// generation, in the same transaction, so a delta left over from before it (a power loss between the
// rename and the removal of the delta) is never replayed onto the newer file.

const (
	deltaMagic = "OCDELTA1"
	deltaHead  = len(deltaMagic) + 8
	// DeltaMax is the delta's size past which the next write is a full one.
	DeltaMax = 2 << 20
	// maxRecord bounds one record's length as read, so a damaged length cannot ask for gigabytes.
	maxRecord = 64 << 20
	// metaBucket holds the file's generation; no keeper's bucket.
	metaBucket = "_store"
	genKey     = "gen"
	// fullKey: when the file was written whole (task 208), so the weekly full write counts across
	// restarts
	fullKey = "full"
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// DeltaPath is the delta log beside a database file.
func DeltaPath(path string) string { return path + ".delta" }

// The payload: a version byte, then operations - 'S' a series (flags 1 = Replace, bucket, name,
// the row count, each row's time as a signed varint of nanoseconds after the previous row's and its
// value), 'E' an entry (bucket, group, key, 1 and the value or 0 for a delete). Strings and values
// are a uvarint length and the bytes.
const payloadV1 = 1

func appendStr(b []byte, s []byte) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func encodeDelta(series []Series, entries []Entry) ([]byte, error) {
	raw := []byte{payloadV1}
	for _, s := range series {
		flags := byte(0)
		if s.Replace {
			flags = 1
		}
		raw = append(raw, 'S', flags)
		raw = appendStr(raw, []byte(s.Bucket))
		raw = appendStr(raw, []byte(s.Name))
		raw = binary.AppendUvarint(raw, uint64(len(s.Rows)))
		var prev int64
		for _, r := range s.Rows {
			n := r.At.UnixNano()
			if n < 0 {
				n = 0
			}
			raw = binary.AppendVarint(raw, n-prev)
			prev = n
			raw = appendStr(raw, r.Value)
		}
	}
	for _, e := range entries {
		raw = append(raw, 'E')
		raw = appendStr(raw, []byte(e.Bucket))
		raw = appendStr(raw, []byte(e.Group))
		raw = appendStr(raw, []byte(e.Key))
		if e.Value == nil {
			raw = append(raw, 0)
		} else {
			raw = append(raw, 1)
			raw = appendStr(raw, e.Value)
		}
	}
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var errPayload = errors.New("damaged delta record")

type payloadReader struct{ b []byte }

func (p *payloadReader) uvarint() (uint64, error) {
	v, n := binary.Uvarint(p.b)
	if n <= 0 {
		return 0, errPayload
	}
	p.b = p.b[n:]
	return v, nil
}

func (p *payloadReader) varint() (int64, error) {
	v, n := binary.Varint(p.b)
	if n <= 0 {
		return 0, errPayload
	}
	p.b = p.b[n:]
	return v, nil
}

func (p *payloadReader) bytes() ([]byte, error) {
	n, err := p.uvarint()
	if err != nil || n > uint64(len(p.b)) {
		return nil, errPayload
	}
	v := append([]byte{}, p.b[:n]...)
	p.b = p.b[n:]
	return v, nil
}

func (p *payloadReader) byte1() (byte, error) {
	if len(p.b) == 0 {
		return 0, errPayload
	}
	c := p.b[0]
	p.b = p.b[1:]
	return c, nil
}

func decodeDelta(comp []byte) ([]Series, []Entry, error) {
	raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(comp)))
	if err != nil {
		return nil, nil, errPayload
	}
	p := &payloadReader{b: raw}
	if v, err := p.byte1(); err != nil || v != payloadV1 {
		return nil, nil, errPayload
	}
	var series []Series
	var entries []Entry
	for len(p.b) > 0 {
		op, _ := p.byte1()
		switch op {
		case 'S':
			flags, err := p.byte1()
			if err != nil {
				return nil, nil, err
			}
			bucket, err := p.bytes()
			if err != nil {
				return nil, nil, err
			}
			name, err := p.bytes()
			if err != nil {
				return nil, nil, err
			}
			n, err := p.uvarint()
			if err != nil || n > uint64(len(p.b)) {
				return nil, nil, errPayload
			}
			s := Series{Bucket: string(bucket), Name: string(name), Replace: flags&1 != 0, Rows: make([]Row, 0, n)}
			var at int64
			for range n {
				d, err := p.varint()
				if err != nil {
					return nil, nil, err
				}
				at += d
				v, err := p.bytes()
				if err != nil {
					return nil, nil, err
				}
				s.Rows = append(s.Rows, Row{At: timeOf(at), Value: v})
			}
			series = append(series, s)
		case 'E':
			var f [3][]byte
			for i := range f {
				v, err := p.bytes()
				if err != nil {
					return nil, nil, err
				}
				f[i] = v
			}
			e := Entry{Bucket: string(f[0]), Group: string(f[1]), Key: string(f[2])}
			has, err := p.byte1()
			if err != nil {
				return nil, nil, err
			}
			if has == 1 {
				if e.Value, err = p.bytes(); err != nil {
					return nil, nil, err
				}
				if e.Value == nil {
					e.Value = []byte{}
				}
			}
			entries = append(entries, e)
		default:
			return nil, nil, errPayload
		}
	}
	return series, entries, nil
}

// deltaRead is what a delta file holds for a generation.
type deltaRead struct {
	series  []Series
	entries []Entry
	records int
	// valid is the length up to the last good record; size the file's; a torn or damaged tail is
	// size - valid bytes
	valid, size int64
	// stale: the file belongs to another generation (or has no head) and was not read
	stale bool
}

// readDelta reads the delta at path for the file's generation gen. No file is an empty answer.
func readDelta(path string, gen uint64) (deltaRead, error) {
	var d deltaRead
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	d.size = int64(len(b))
	if len(b) < deltaHead || string(b[:len(deltaMagic)]) != deltaMagic || binary.BigEndian.Uint64(b[len(deltaMagic):deltaHead]) != gen {
		d.stale = true
		return d, nil
	}
	off := deltaHead
	d.valid = int64(off)
	for off+8 <= len(b) {
		n := int(binary.BigEndian.Uint32(b[off:]))
		sum := binary.BigEndian.Uint32(b[off+4:])
		if n > maxRecord || off+8+n > len(b) {
			break
		}
		rec := b[off+8 : off+8+n]
		if crc32.Checksum(rec, crcTable) != sum {
			break
		}
		s, e, err := decodeDelta(rec)
		if err != nil {
			break
		}
		d.series, d.entries = append(d.series, s...), append(d.entries, e...)
		d.records++
		off += 8 + n
		d.valid = int64(off)
	}
	return d, nil
}

// appendDelta appends one record of series and entries to the delta at path, for generation gen;
// size is what the caller knows the file's valid length to be (0: none yet). A failed append leaves
// the file at size. It answers the new length.
func appendDelta(path string, gen uint64, size int64, series []Series, entries []Entry) (int64, error) {
	comp, err := encodeDelta(series, entries)
	if err != nil {
		return size, err
	}
	if len(comp) > maxRecord {
		return size, fmt.Errorf("a delta record of %d bytes is too large", len(comp))
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return size, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return size, err
	}
	created := fi.Size() == 0
	if size < int64(deltaHead) || fi.Size() < size {
		size = 0 // a new file, or one that is not what we wrote: start it anew
	}
	if fi.Size() != size {
		if err := f.Truncate(size); err != nil {
			return size, err
		}
	}
	var buf []byte
	if size == 0 {
		buf = append(buf, deltaMagic...)
		buf = binary.BigEndian.AppendUint64(buf, gen)
	}
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(comp)))
	buf = binary.BigEndian.AppendUint32(buf, crc32.Checksum(comp, crcTable))
	buf = append(buf, comp...)
	if _, err := f.WriteAt(buf, size); err != nil {
		_ = f.Truncate(size)
		return size, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(size)
		return size, err
	}
	if created {
		syncDir(filepath.Dir(path))
	}
	return size + int64(len(buf)), nil
}

// syncDir makes a rename or a new file in dir durable; a failure is not fatal (the data is
// synced, only the name might be lost to a power loss).
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// replayRings applies the delta's series of one bucket onto what the file holds: a Replace series
// starts anew, rows with a time already there overwrite it, each series is cut to its newest n
// rows; a series left empty is dropped.
func replayRings(rings map[string][]Row, bucket string, series []Series, n int) {
	touched := map[string]bool{}
	for _, s := range series {
		if s.Bucket != bucket {
			continue
		}
		cur := rings[s.Name]
		if s.Replace {
			cur = nil
		}
		rings[s.Name] = append(cur, s.Rows...)
		touched[s.Name] = true
	}
	for name := range touched {
		rows := rings[name]
		// stable: of two rows with one time the later one (the delta's) wins
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].At.Before(rows[j].At) })
		out := rows[:0]
		for i, r := range rows {
			if i+1 < len(rows) && rows[i+1].At.Equal(r.At) {
				continue
			}
			out = append(out, r)
		}
		if len(out) > n {
			out = slices.Clone(out[len(out)-n:])
		}
		if len(out) == 0 {
			delete(rings, name)
			continue
		}
		rings[name] = out
	}
}

// replayEntries applies the delta's entries of one bucket onto what the file holds.
func replayEntries(groups map[string]map[string][]byte, bucket string, entries []Entry) {
	for _, e := range entries {
		if e.Bucket != bucket {
			continue
		}
		g := groups[e.Group]
		if e.Value == nil {
			if g != nil {
				delete(g, e.Key)
			}
			continue
		}
		if g == nil {
			g = map[string][]byte{}
			groups[e.Group] = g
		}
		g[e.Key] = e.Value
	}
}
