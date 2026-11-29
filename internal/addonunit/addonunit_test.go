package addonunit

import (
	"strings"
	"testing"
)

func TestDropInValidate(t *testing.T) {
	good := []DropIn{
		{ID: "x", Mode: "root"},
		{ID: "x", Mode: "root", MayMount: true},
		{ID: "x.y-z", Mode: "confined", UID: MinUID, Groups: []string{"certs", "dialout"}, Capabilities: []string{"CAP_NET_BIND_SERVICE"}, Paths: []string{"/media", "/usr/local/x"}},
	}
	for _, d := range good {
		if err := d.Validate(); err != nil {
			t.Errorf("%+v: %v", d, err)
		}
	}
	bad := map[string]DropIn{
		"id":            {ID: "../x", Mode: "root"},
		"id newline":    {ID: "x\n", Mode: "root"},
		"mode":          {ID: "x", Mode: "user"},
		"root uid":      {ID: "x", Mode: "root", UID: 30001},
		"root grants":   {ID: "x", Mode: "root", Capabilities: []string{"CAP_NET_RAW"}},
		"confined 0":    {ID: "x", Mode: "confined"},
		"system uid":    {ID: "x", Mode: "confined", UID: MinUID - 1},
		"mount":         {ID: "x", Mode: "confined", UID: MinUID, MayMount: true},
		"group occ":     {ID: "x", Mode: "confined", UID: MinUID, Groups: []string{"occulite"}},
		"group shape":   {ID: "x", Mode: "confined", UID: MinUID, Groups: []string{"a b"}},
		"cap admin":     {ID: "x", Mode: "confined", UID: MinUID, Capabilities: []string{"CAP_SYS_ADMIN"}},
		"cap shape":     {ID: "x", Mode: "confined", UID: MinUID, Capabilities: []string{"CAP_X\nUser=root"}},
		"path newline":  {ID: "x", Mode: "confined", UID: MinUID, Paths: []string{"/x\nExecStartPre=+/bin/sh"}},
		"path relative": {ID: "x", Mode: "confined", UID: MinUID, Paths: []string{"x"}},
		"path dots":     {ID: "x", Mode: "confined", UID: MinUID, Paths: []string{"/usr/../etc"}},
		"path spec":     {ID: "x", Mode: "confined", UID: MinUID, Paths: []string{"/%h"}},
	}
	for name, d := range bad {
		if err := d.Validate(); err == nil {
			t.Errorf("%s: %+v accepted", name, d)
		}
	}
}

func TestRender(t *testing.T) {
	if got := (DropIn{ID: "x", Mode: "root"}).Render(); !strings.HasSuffix(got, "# mode=root\n[Service]\nCapabilityBoundingSet=~CAP_SYS_ADMIN\n") {
		t.Errorf("root:\n%s", got)
	}
	if got := (DropIn{ID: "x", Mode: "root", MayMount: true}).Render(); strings.Contains(got, "[Service]") {
		t.Errorf("may mount:\n%s", got)
	}
	got := (DropIn{ID: "x", Mode: "confined", UID: 30002, Groups: []string{"certs"}, Paths: []string{"/media"}}).Render()
	for _, want := range []string{"# mode=confined uid=30002\n[Service]\nUser=addon-x\nGroup=addon-x\nSupplementaryGroups=certs\nCapabilityBoundingSet=\n", "RuntimeDirectory=addon-x\n", " -/var/tmp -/media\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("confined lacks %q:\n%s", want, got)
		}
	}
	// openccu-lite task 399: the restore hook as ExecStartPre, never with "+", in both modes
	got = (DropIn{ID: "x", Mode: "confined", UID: 30002, RestoreHook: "bin/backup-restore"}).Render()
	if !strings.HasSuffix(got, "ExecStartPre=-/usr/local/addons/x/bin/backup-restore\n") || strings.Contains(got, "ExecStartPre=+") {
		t.Errorf("confined restore hook:\n%s", got)
	}
	if got := (DropIn{ID: "x", Mode: "root", RestoreHook: "bin/backup-restore"}).Render(); !strings.HasSuffix(got, "[Service]\nCapabilityBoundingSet=~CAP_SYS_ADMIN\n# backup restore hook (the manifest's backup.restore): puts a restored snapshot back where the data lives\nExecStartPre=-/usr/local/addons/x/bin/backup-restore\n") {
		t.Errorf("root restore hook:\n%s", got)
	}
	if got := (DropIn{ID: "x", Mode: "root", MayMount: true, RestoreHook: "bin/backup-restore"}).Render(); !strings.Contains(got, "[Service]\n# backup restore hook") || !strings.HasSuffix(got, "ExecStartPre=-/usr/local/addons/x/bin/backup-restore\n") || strings.Contains(got, "CapabilityBoundingSet") {
		t.Errorf("may mount with a restore hook:\n%s", got)
	}
	for _, bad := range []string{"/usr/local/addons/x/bin/r", "bin/../r", "./r", "bin/", "+bin/r"} {
		if (DropIn{ID: "x", Mode: "confined", UID: 30002, RestoreHook: bad}).Validate() == nil || (DropIn{ID: "x", Mode: "root", RestoreHook: bad}).Validate() == nil {
			t.Errorf("restore hook %q accepted", bad)
		}
	}
	if (DropIn{ID: "x", Mode: "root", RestoreHook: "bin/restore"}).Validate() != nil || (DropIn{ID: "x", Mode: "confined", UID: 30002, RestoreHook: "bin/restore"}).Validate() != nil {
		t.Error("a well-formed restore hook refused")
	}
	if RenderNeeds(nil) != "none\n" || RenderNeeds([]string{"hs485d", "rfd"}) != "rfd hs485d\n" || RenderStart() != "early\n" {
		t.Error("needs or start")
	}
	if ValidateNeeds([]string{"rfd", "rfd"}) == nil || ValidateNeeds([]string{"sshd"}) == nil || ValidateNeeds(nil) != nil {
		t.Error("ValidateNeeds")
	}
}

func TestFileContent(t *testing.T) {
	d := &DropIn{ID: "x", Mode: "root"}
	none := []string{}
	d0, d1, d30, dMax, dNeg, dOver := 0, 1, 30, MaxStartDelay, -5, MaxStartDelay+1
	for _, c := range []struct {
		kind, id string
		f        File
		text     string
		remove   bool
		ok       bool
	}{
		{KindDropIn, "x", File{DropIn: d}, d.Render(), false, true},
		{KindDropIn, "y", File{DropIn: d}, "", false, false},
		{KindDropIn, "x", File{Early: true}, "", false, false},
		{KindNeeds, "x", File{Needs: &none}, "none\n", false, true},
		{KindNeeds, "x", File{DropIn: d}, "", false, false},
		{KindStart, "x", File{Early: true}, "early\n", false, true},
		{KindStart, "x", File{Remove: true}, "", true, true},
		{KindStart, "x", File{Remove: true, Early: true}, "", false, false},
		{KindStart, "x", File{}, "", false, false},
		{".json", "x", File{Early: true}, "", false, false},
		// openccu-lite task 369: the start delay
		{KindDelay, "x", File{Delay: &d30}, "30\n", false, true},
		{KindDelay, "x", File{Delay: &d1}, "1\n", false, true},
		{KindDelay, "x", File{Delay: &dMax}, "600\n", false, true},
		{KindDelay, "x", File{Delay: &d0}, "", false, false},
		{KindDelay, "x", File{Delay: &dNeg}, "", false, false},
		{KindDelay, "x", File{Delay: &dOver}, "", false, false},
		{KindDelay, "x", File{Early: true}, "", false, false},
		{KindDelay, "x", File{Remove: true}, "", true, true},
		{KindDelay, "x", File{Remove: true, Delay: &d30}, "", false, false},
		{KindStart, "x", File{Delay: &d30}, "", false, false},
	} {
		text, remove, err := c.f.Content(c.kind, c.id)
		if (err == nil) != c.ok || text != c.text || remove != c.remove {
			t.Errorf("%s %s %+v: %q %v %v", c.kind, c.id, c.f, text, remove, err)
		}
	}
}

// occulited task 199: the watchdog in all three shapes of drop-in, the range checked, and no
// watchdog line without the field.
func TestWatchdog(t *testing.T) {
	const wd = "# watchdog (the manifest's runtime.watchdog_seconds): the addon's daemon sends WATCHDOG=1 to $NOTIFY_SOCKET; a hung one is killed and started again\nWatchdogSec=45s\nNotifyAccess=all\nRestart=on-watchdog\nRestartSec=2s\n"
	confined := DropIn{ID: "x", Mode: "confined", UID: 30002, Capabilities: []string{"CAP_NET_BIND_SERVICE"}, RestoreHook: "bin/restore", WatchdogSec: 45}
	got := confined.Render()
	if !strings.HasSuffix(got, "ExecStartPre=-/usr/local/addons/x/bin/restore\n"+wd) {
		t.Errorf("confined:\n%s", got)
	}
	// the confinement is the same with and without the watchdog
	without := confined
	without.WatchdogSec = 0
	if strings.TrimSuffix(got, wd) != without.Render() || strings.Contains(without.Render(), "Watchdog") || strings.Contains(without.Render(), "NotifyAccess") {
		t.Errorf("the watchdog changed more than its own lines:\n%s\n---\n%s", got, without.Render())
	}
	if uid, ok := ConfinedUID("x", got); !ok || uid != 30002 {
		t.Errorf("ConfinedUID %d %v", uid, ok)
	}
	if got := (DropIn{ID: "x", Mode: "root", WatchdogSec: 45}).Render(); !strings.HasSuffix(got, "[Service]\nCapabilityBoundingSet=~CAP_SYS_ADMIN\n"+wd) {
		t.Errorf("root:\n%s", got)
	}
	// a root addon that may mount had no [Service] section; the watchdog needs one
	if got := (DropIn{ID: "x", Mode: "root", MayMount: true, WatchdogSec: 45}).Render(); !strings.HasSuffix(got, "# may mount: the addon's entry declares CAP_SYS_ADMIN\n[Service]\n"+wd) || strings.Contains(got, "CapabilityBoundingSet") {
		t.Errorf("may mount:\n%s", got)
	}
	if got := (DropIn{ID: "x", Mode: "root", MayMount: true}).Render(); strings.Contains(got, "[Service]") {
		t.Errorf("may mount without a watchdog grew a section:\n%s", got)
	}
	for _, n := range []int{-1, 1, 9, 601, 3600} {
		if (DropIn{ID: "x", Mode: "confined", UID: 30002, WatchdogSec: n}).Validate() == nil || (DropIn{ID: "x", Mode: "root", WatchdogSec: n}).Validate() == nil {
			t.Errorf("watchdog %d accepted", n)
		}
	}
	for _, n := range []int{0, 10, 600} {
		if err := (DropIn{ID: "x", Mode: "confined", UID: 30002, WatchdogSec: n}).Validate(); err != nil {
			t.Errorf("watchdog %d: %v", n, err)
		}
		if err := (DropIn{ID: "x", Mode: "root", WatchdogSec: n}).Validate(); err != nil {
			t.Errorf("root watchdog %d: %v", n, err)
		}
	}
	// through the helper's operation as well
	f := File{DropIn: &DropIn{ID: "x", Mode: "root", WatchdogSec: 5}}
	if _, _, err := f.Content(KindDropIn, "x"); err == nil {
		t.Error("the helper wrote a 5 s watchdog")
	}
}
