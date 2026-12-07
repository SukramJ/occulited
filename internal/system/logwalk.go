package system

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// B-226: a read over every boot with the journal's copies on a stick or a share, boot by boot.
//
// One journalctl over every copy of every boot - sourceArgsFor("") - opened and merged them all
// for the newest 200 lines: 3.8-5 s for a unit's page on an idle Pi 3 with seven boots of copies,
// more than the read's limit of 20 s on a busy one, where the running boot's files alone answered
// in 0.06 s. The walk reads the running boot's files first - the RAM journal, this boot's folder
// and a folder that is not a boot's - and an earlier boot's folder only while the page is not
// full, newest boot first. A page before a cursor starts in the cursor's boot, a page after one
// or the oldest page walks the other way. The boots follow each other in the answer as they
// followed each other on the system; within a boot journalctl keeps its order.

// journalGroup is the files of one boot in a walk: the running boot's group (boot "", the RAM
// journal, its folder and the unsorted rest) or an earlier boot's folder.
type journalGroup struct {
	boot  string
	files []string // --file= arguments
	// the span of the folder's entries from its files' headers; known is false where a header
	// could not be read, and such a group is never skipped by a time range
	head, tail time.Time
	known      bool
}

// walkGroups are the groups of a read over every boot, the running boot's first and then the
// earlier boots newest first; nil where one journalctl reads the query as before - a read of one
// boot, the kernel's log (this boot), no copies, or no earlier boot's folder.
func (j JournalLog) walkGroups(q LogQuery) []journalGroup {
	if q.Boot != "" || q.Kernel || q.Follow {
		return nil
	}
	earlier, rest, ok := j.bootFolders()
	if !ok || len(earlier) == 0 {
		return nil
	}
	groups := []journalGroup{{files: rest}}
	var older []journalGroup
	for boot, files := range earlier {
		g := journalGroup{boot: boot, files: fileArgs(j.Root, files), known: true}
		for _, f := range files {
			h, ok := journalHeader(f)
			if !ok || h.headRealtime == 0 || h.tailRealtime == 0 || h.tailRealtime > uint64(1)<<62 {
				g.known = false
				continue
			}
			head, tail := time.UnixMicro(int64(h.headRealtime)), time.UnixMicro(int64(h.tailRealtime))
			if g.head.IsZero() || head.Before(g.head) {
				g.head = head
			}
			if tail.After(g.tail) {
				g.tail = tail
			}
		}
		if g.tail.IsZero() {
			g.known = false
		}
		older = append(older, g)
	}
	// newest first by the last entry; a folder without a readable header last, then by name
	slices.SortFunc(older, func(a, b journalGroup) int {
		if c := b.tail.Compare(a.tail); c != 0 {
			return c
		}
		return strings.Compare(a.boot, b.boot)
	})
	return append(groups, older...)
}

// walkBudget: once the page has a line, a walk that has taken this long answers with what it has
// (Cut), and the page reads on from its oldest line when scrolled there - a quiet unit's lines of
// many boots come in pages instead of one long wait.
var walkBudget = 2 * time.Second

// cursorBoot is the boot a journal cursor lies in (its b= field), "" where it names none.
func cursorBoot(cursor string) string {
	for _, f := range strings.Split(cursor, ";") {
		if b, ok := strings.CutPrefix(f, "b="); ok && bootIDRe.MatchString(b) {
			return b
		}
	}
	return ""
}

// readWalk reads a page over every boot group by group (B-226): backward - the newest page or the
// page before a cursor - from the newest group to the oldest, forward - the oldest page or the page
// after a cursor - the other way. The group of the cursor's boot is read from the cursor, every
// later one from its near end, until the page is full, the time range is passed, the groups run
// out, walkBudget is spent or the read's limit is reached; the last two answer with the lines read
// so far, Cut.
func (j JournalLog) readWalk(ctx context.Context, q LogQuery, groups []journalGroup, place func(string) (time.Time, bool)) (LogPage, error) {
	forward := q.Head || q.After != ""
	order := make([]int, len(groups))
	for i := range order {
		order[i] = i
	}
	if forward {
		slices.Reverse(order) // oldest first
	}
	cursor := q.Before
	if forward {
		cursor = q.After
	}
	if cursor != "" {
		// the walk starts in the cursor's boot: an earlier boot's folder, or else the running
		// boot's group, which holds every boot that has no folder of its own
		start := 0
		if b := cursorBoot(cursor); b != "" {
			if k := slices.IndexFunc(groups, func(g journalGroup) bool { return g.boot == b }); k > 0 {
				start = k
			}
		}
		order = order[slices.Index(order, start):]
	}
	since, hasSince := j.timeBound(q.Since)
	until, hasUntil := j.timeBound(q.Until)
	began := j.now()
	var page LogPage
	for n, i := range order {
		g := groups[i]
		if g.boot != "" && g.known {
			// a boot wholly outside the time range is not opened
			if hasSince && g.tail.Before(since) || hasUntil && g.head.After(until) {
				continue
			}
		}
		gq := q
		gq.Limit = q.Limit - len(page.Lines)
		if n > 0 || cursor == "" {
			// from the group's near end: its newest lines, or (forward) its oldest
			gq.Before, gq.After, gq.Head = "", "", forward
		}
		tries := 0
		lines, err := j.readFiles(ctx, gq, func() []string {
			if tries++; tries == 1 {
				return g.files
			}
			return j.groupFiles(q, g.boot) // a retry lists the group's files again
		}, place)
		if err != nil {
			if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && len(page.Lines) > 0 {
				page.Cut = true
				return page, nil
			}
			return LogPage{}, timeoutErr(ctx, err)
		}
		if forward {
			page.Lines = append(page.Lines, lines...)
		} else {
			page.Lines = append(lines, page.Lines...)
		}
		if len(page.Lines) >= q.Limit {
			break
		}
		if n < len(order)-1 && len(page.Lines) > 0 && j.now().Sub(began) >= walkBudget {
			page.Cut = true
			break
		}
	}
	if page.Lines == nil {
		page.Lines = []LogLine{}
	}
	return page, nil
}

// groupFiles lists one group's files again (a retry: a copy may have moved a RAM file meanwhile).
func (j JournalLog) groupFiles(q LogQuery, boot string) []string {
	for _, g := range j.walkGroups(q) {
		if g.boot == boot {
			return g.files
		}
	}
	return nil
}

// exportGroups is the download's walk over every boot (B-226): the groups oldest first, without
// those wholly outside the time range; nil where one journalctl reads the query.
func (j JournalLog) exportGroups(q LogQuery) []journalGroup {
	groups := j.walkGroups(q)
	if groups == nil {
		return nil
	}
	since, hasSince := j.timeBound(q.Since)
	until, hasUntil := j.timeBound(q.Until)
	var out []journalGroup
	for i := len(groups) - 1; i >= 0; i-- {
		g := groups[i]
		if g.boot != "" && g.known && (hasSince && g.tail.Before(since) || hasUntil && g.head.After(until)) {
			continue
		}
		out = append(out, g)
	}
	return out
}
