// Package devimg maps a device type to its picture (occulited task 39): the CCU's WebUI catalogue
// /www/config/devdescr/DEVDB.tcl - which openccu-lite ships with the pictures under
// /www/config/img/devices/{50,250}, served by lighttpd at the CCU's URLs - names in its DEV_PATHS
// array, per type, the picture of each size. The Status page's service messages show the 50 px one.
//
// The file is Tcl: `array set DEV_PATHS {<type> {{50 <path>} {250 <path>}} ...}`, a type with a
// space in braces. It is read once and again when its modification time changes.
//
// Beside it, the fragments of addons that bring device data (occulited task 200: the manifest's devices block,
// placed by the privilege helper as <id>.devdb.tcl in FragmentDir, the same DEV_PATHS form) add the
// types the image does not know; a type of the image's catalogue is never taken from a fragment.
package devimg

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// DefaultPath is the catalogue on the image.
const DefaultPath = "/www/config/devdescr/DEVDB.tcl"

// DefaultFragmentDir is where the addons' fragments are (priv.DeviceDataDir).
const DefaultFragmentDir = "/usr/local/etc/config/addon-devicedata"

// FragmentSuffix names a fragment in the fragment directory.
const FragmentSuffix = ".devdb.tcl"

// Catalog answers a type's picture.
type Catalog struct {
	Path string
	// FragmentDir is where the addons' fragments are; "" is DefaultFragmentDir, "-" none.
	FragmentDir string

	mu    sync.Mutex
	sig   string            // the files' names, sizes and times when last read
	paths map[string]string // type -> the 50 px picture's URL path
	lower map[string]string // lower-case type -> the same
}

// Image is the URL path of a type's small picture ("/config/img/devices/50/…png"), "" when the
// catalogue has none. An exact match first, then one that ignores case (HMIP-WRC2 / HmIP-WRC2).
func (c *Catalog) Image(typ string) string {
	if typ == "" {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	if p, ok := c.paths[typ]; ok {
		return p
	}
	return c.lower[strings.ToLower(typ)]
}

// files are the catalogue and the fragments, the catalogue first, the fragments by name.
func (c *Catalog) files() []string {
	p := c.Path
	if p == "" {
		p = DefaultPath
	}
	out := []string{p}
	dir := c.FragmentDir
	if dir == "" {
		dir = DefaultFragmentDir
	}
	if dir == "-" {
		return out
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	var frags []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), FragmentSuffix) && e.Type().IsRegular() {
			frags = append(frags, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(frags)
	return append(out, frags...)
}

func (c *Catalog) loadLocked() {
	files := c.files()
	var sig strings.Builder
	any := false
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil {
			any = true
			fmt.Fprintf(&sig, "%s %d %d\n", f, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	if !any {
		c.paths, c.lower, c.sig = nil, nil, ""
		return
	}
	if c.paths != nil && sig.String() == c.sig {
		return
	}
	paths := map[string]string{}
	for i, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for k, v := range Parse(string(b)) {
			if _, taken := paths[k]; taken && i > 0 {
				continue // a fragment never replaces the image's picture, nor an earlier fragment's
			}
			paths[k] = v
		}
	}
	c.paths = paths
	c.lower = make(map[string]string, len(c.paths))
	for k, v := range c.paths {
		c.lower[strings.ToLower(k)] = v
	}
	c.sig = sig.String()
}

// Parse reads DEV_PATHS out of the catalogue's text: type -> the 50 px picture's path. Only paths
// under /config/img/devices/ are taken.
func Parse(text string) map[string]string {
	out := map[string]string{}
	for typ, sizes := range ParseAll(text) {
		if p, ok := sizes["50"]; ok {
			out[typ] = p
		}
	}
	return out
}

// ParseAll reads DEV_PATHS out of the catalogue's text with every size: type -> size -> path. Only
// paths under /config/img/devices/ without a ".." are taken; a type without one is left out.
func ParseAll(text string) map[string]map[string]string {
	out := map[string]map[string]string{}
	i := strings.Index(text, "array set DEV_PATHS")
	if i < 0 {
		return out
	}
	rest := text[i+len("array set DEV_PATHS"):]
	j := strings.IndexByte(rest, '{')
	if j < 0 {
		return out
	}
	body, ok := braced(rest[j:])
	if !ok {
		return out
	}
	items := list(body)
	for k := 0; k+1 < len(items); k += 2 {
		typ := strings.Join(strings.Fields(items[k]), " ")
		for _, pair := range list(items[k+1]) {
			f := list(pair)
			if len(f) == 2 && strings.HasPrefix(f[1], "/config/img/devices/") && !strings.Contains(f[1], "..") {
				if out[typ] == nil {
					out[typ] = map[string]string{}
				}
				out[typ][f[0]] = f[1]
			}
		}
	}
	return out
}

// braced answers the text inside the brace s starts with, up to its matching brace.
func braced(s string) (string, bool) {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[1:i], true
			}
		}
	}
	return "", false
}

// list splits a Tcl list into its elements: words separated by white space, a braced word as one
// element without its braces.
func list(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '{' {
			inner, ok := braced(s[i:])
			if !ok {
				break
			}
			out = append(out, inner)
			i += len(inner) + 2
			continue
		}
		k := i
		for k < len(s) && s[k] != ' ' && s[k] != '\t' && s[k] != '\n' && s[k] != '\r' {
			k++
		}
		out = append(out, s[i:k])
		i = k
	}
	return out
}
