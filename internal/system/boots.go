package system

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The boots of the journal (task 93): the Log page's boot selector, and the boot a log query is
// narrowed to.

// Boot is one boot the journal holds.
type Boot struct {
	// Index is journalctl's offset: 0 the newest boot in the journal, -1 the one before it
	Index  int    `json:"index"`
	BootID string `json:"boot_id"`
	First  string `json:"first,omitempty"` // RFC 3339: the boot's first entry in the journal
	Last   string `json:"last,omitempty"`  // and its last one
}

var (
	bootIDRe     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	bootOffsetRe = regexp.MustCompile(`^(0|-[1-9][0-9]{0,3})$`)
)

// ValidBoot tells whether s names a boot the way the log routes take it: "", a boot id of 32 hex
// digits in lower case, 0 or a negative offset. A positive offset, which journalctl counts from the
// oldest boot, is not taken: it names another boot every time the journal is vacuumed.
func ValidBoot(s string) bool {
	return s == "" || bootIDRe.MatchString(s) || bootOffsetRe.MatchString(s)
}

// NormalizeBoot writes a boot as the log routes take it: lower case, and a boot id in /proc's
// UUID form without its dashes, as journalctl prints ids.
func NormalizeBoot(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) == 36 && strings.Count(s, "-") == 4 {
		s = strings.ReplaceAll(s, "-", "")
	}
	return s
}

// BootID is this boot's id as journalctl prints it; "" where /proc does not tell.
func (r Root) BootID() string {
	return NormalizeBoot(readFile(r.join("/proc/sys/kernel/random/boot_id")))
}

// IsThisBoot tells whether b names the running boot: "", 0 or this boot's own id.
func (r Root) IsThisBoot(b string) bool {
	if b == "" || b == "0" {
		return true
	}
	id := r.BootID()
	return id != "" && b == id
}

// Uptime is the time since the kernel started, the clock of systemd's monotonic stamps and of the
// kernel's own.
func (r Root) Uptime() (time.Duration, bool) {
	f := strings.Fields(readFile(r.join("/proc/uptime")))
	if len(f) == 0 {
		return 0, false
	}
	s, err := strconv.ParseFloat(f[0], 64)
	if err != nil || s <= 0 {
		return 0, false
	}
	return time.Duration(s * float64(time.Second)), true
}

// Boots lists the boots the journal holds, oldest first as journalctl lists them.
func (j JournalLog) Boots(ctx context.Context) ([]Boot, error) {
	if earlier, rest, ok := j.bootFolders(); ok {
		return j.bootsByFolder(ctx, earlier, rest)
	}
	return j.listBoots(ctx, j.sourceArgs())
}

func (j JournalLog) listBoots(ctx context.Context, files []string) ([]Boot, error) {
	args := append([]string{"--list-boots", "-o", "json", "--no-pager", "-q"}, files...)
	var out []byte
	var err error
	if j.Run != nil {
		out, err = j.Run(ctx, "journalctl", args...)
	} else {
		out, err = exec.CommandContext(ctx, "journalctl", args...).Output()
	}
	if err != nil {
		return nil, fmt.Errorf("journalctl --list-boots: %w", err)
	}
	return ParseListBoots(out, time.Local)
}

// bootFolders splits the copies on a stick or a share into the earlier boots' folders (their
// files, below the Root) and the rest - the RAM journal, the running boot's folder and any folder
// that is not a boot's - as --file arguments. ok is false without such copies.
func (j JournalLog) bootFolders() (earlier map[string][]string, rest []string, ok bool) {
	if j.Root == "" {
		return nil, nil, false
	}
	dir := j.Root.JournalStickDir()
	if dir == "" {
		return nil, nil, false
	}
	this, mid := j.Root.BootID(), j.Root.machineID()
	entries, _ := os.ReadDir(j.Root.join(dir))
	earlier = map[string][]string{}
	var others []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		files, _ := filepath.Glob(j.Root.join(dir + "/" + e.Name() + "/*.journal"))
		if len(files) == 0 {
			continue
		}
		if bootIDRe.MatchString(e.Name()) && e.Name() != this && e.Name() != mid {
			earlier[e.Name()] = files
			continue
		}
		others = append(others, files...)
	}
	if len(earlier) == 0 && len(others) == 0 {
		return nil, nil, false
	}
	return earlier, fileArgs(j.Root, append(j.Root.ramJournalFiles(), others...)), true
}

// bootFolderLists keeps each earlier boot's folder's --list-boots answer while its files stay the
// same (task 197): an earlier boot's copies only change when the limit removes them, so the boot
// list after a copy reads the running boot's files and the folders that changed, not every copy.
var bootFolderLists struct {
	mu sync.Mutex
	m  map[string]folderBoots
}

type folderBoots struct {
	sig   string
	boots []Boot
}

// folderSig names a folder's files by name and size.
func folderSig(files []string) string {
	var b strings.Builder
	for _, f := range files {
		b.WriteString(filepath.Base(f))
		if st, err := os.Stat(f); err == nil {
			b.WriteString(":" + strconv.FormatInt(st.Size(), 10))
		}
		b.WriteByte('|')
	}
	return b.String()
}

// bootsByFolder is Boots from one --list-boots per earlier boot's folder (kept while the folder is
// unchanged) and one over the rest, merged by boot and numbered as journalctl numbers them: the
// newest 0, the ones before it -1, -2, …
func (j JournalLog) bootsByFolder(ctx context.Context, earlier map[string][]string, rest []string) ([]Boot, error) {
	var all []Boot
	if len(rest) > 0 {
		var err error
		if all, err = j.listBoots(ctx, rest); err != nil {
			return nil, err
		}
	}
	c := &bootFolderLists
	for _, files := range earlier {
		key := filepath.Dir(files[0])
		sig := folderSig(files)
		c.mu.Lock()
		kept, ok := c.m[key]
		c.mu.Unlock()
		if !ok || kept.sig != sig {
			boots, err := j.listBoots(ctx, fileArgs(j.Root, files))
			if err != nil {
				return nil, err
			}
			kept = folderBoots{sig: sig, boots: boots}
			c.mu.Lock()
			if c.m == nil {
				c.m = map[string]folderBoots{}
			}
			c.m[key] = kept
			c.mu.Unlock()
		}
		all = append(all, kept.boots...)
	}
	// the folders that are gone go from the kept answers
	c.mu.Lock()
	for key := range c.m {
		if _, ok := earlier[filepath.Base(key)]; !ok && strings.HasPrefix(key, string(j.Root)) {
			delete(c.m, key)
		}
	}
	c.mu.Unlock()
	return mergeBoots(all), nil
}

// mergeBoots joins the rows of one boot (its first entry the earliest, its last the latest), puts
// them in the order of their last entries and numbers them, the newest 0.
func mergeBoots(rows []Boot) []Boot {
	at := func(s string) time.Time { t, _ := time.Parse(time.RFC3339, s); return t }
	byID := map[string]int{}
	var out []Boot
	for _, b := range rows {
		i, ok := byID[b.BootID]
		if !ok {
			byID[b.BootID] = len(out)
			out = append(out, b)
			continue
		}
		if b.First != "" && (out[i].First == "" || at(b.First).Before(at(out[i].First))) {
			out[i].First = b.First
		}
		if b.Last != "" && (out[i].Last == "" || at(b.Last).After(at(out[i].Last))) {
			out[i].Last = b.Last
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		la, lb := at(out[a].Last), at(out[b].Last)
		if !la.Equal(lb) {
			return la.Before(lb)
		}
		return at(out[a].First).Before(at(out[b].First))
	})
	for i := range out {
		out[i].Index = i - (len(out) - 1)
	}
	return out
}

// listBootsRe is one row of the text table an older journalctl prints whatever -o says:
// " -1 1e2b…0c Thu 2026-09-10 08:12:03 CEST Thu 2026-09-10 21:40:11 CEST". Before systemd 252 the
// two times were joined by a dash instead of a space, and there was no header line.
var listBootsRe = regexp.MustCompile(`^\s*(-?\d+)\s+([0-9a-f]{32})\s+(?:\w{2,3},?\s+)?(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)(?:\s+[A-Za-z][\w+-]*)?\s*[—–-]?\s*(?:\w{2,3},?\s+)?(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)`)

// ParseListBoots reads `journalctl --list-boots`: the JSON array of systemd 254 and later (index,
// boot_id, first_entry and last_entry in microseconds), one JSON object per line, or the text
// table, whose local times are read in loc.
func ParseListBoots(out []byte, loc *time.Location) ([]Boot, error) {
	trimmed := bytes.TrimSpace(out)
	boots := []Boot{}
	if len(trimmed) == 0 {
		return boots, nil
	}
	var rows []map[string]any
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &rows); err != nil {
			return nil, fmt.Errorf("journalctl --list-boots: %w", err)
		}
	case '{':
		sc := bufio.NewScanner(bytes.NewReader(trimmed))
		for sc.Scan() {
			var row map[string]any
			if json.Unmarshal(sc.Bytes(), &row) == nil {
				rows = append(rows, row)
			}
		}
	default:
		sc := bufio.NewScanner(bytes.NewReader(trimmed))
		for sc.Scan() {
			m := listBootsRe.FindStringSubmatch(sc.Text())
			if m == nil {
				continue
			}
			b := Boot{BootID: m[2]}
			b.Index, _ = strconv.Atoi(m[1])
			if t, err := time.ParseInLocation("2006-01-02 15:04:05", m[3], loc); err == nil {
				b.First = t.Format(time.RFC3339)
			}
			if t, err := time.ParseInLocation("2006-01-02 15:04:05", m[4], loc); err == nil {
				b.Last = t.Format(time.RFC3339)
			}
			boots = append(boots, b)
		}
		return boots, nil
	}
	for _, row := range rows {
		id, _ := row["boot_id"].(string)
		id = NormalizeBoot(id)
		if !bootIDRe.MatchString(id) {
			continue
		}
		b := Boot{BootID: id}
		for _, k := range []string{"index", "idx"} {
			if v, ok := row[k].(float64); ok {
				b.Index = int(v)
				break
			}
		}
		b.First = usecAnyTime(row["first_entry"], loc)
		b.Last = usecAnyTime(row["last_entry"], loc)
		boots = append(boots, b)
	}
	return boots, nil
}

// usecAnyTime is a microsecond stamp of a JSON answer, a number or a numeric string, as RFC 3339.
func usecAnyTime(v any, loc *time.Location) string {
	var us int64
	switch x := v.(type) {
	case float64:
		us = int64(x)
	case string:
		us, _ = strconv.ParseInt(x, 10, 64)
	}
	if us <= 0 {
		return ""
	}
	return time.UnixMicro(us).In(loc).Format(time.RFC3339)
}
