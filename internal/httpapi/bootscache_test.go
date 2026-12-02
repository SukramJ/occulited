package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hobbyquaker/occulited/internal/system"
)

// Task 197: with the journal's copies on a USB stick the boot list is kept until the next copy, not
// 30 s; the running boot's last entry is the time of the answer.
func TestJournalBootsKeptUntilACopy(t *testing.T) {
	root := t.TempDir()
	put := func(p, body string) {
		t.Helper()
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const this = "4c0ffee04c0ffee04c0ffee04c0ffee0"
	put("VERSION", "VERSION=3.89.8\nPRODUCT=rpi4\nPLATFORM=rpi4\n")
	put("etc/config/journal", "STORAGE=ram-sync\nTARGET=usb:LOGSTICK/journal\n")
	put("proc/mounts", "/dev/root / ext4 ro 0 0\n/dev/sdb1 /media/usb2 vfat rw 0 0\n")
	put("proc/sys/kernel/random/boot_id", "4c0ffee0-4c0f-fee0-4c0f-fee04c0ffee0\n")
	put("media/usb2/journal/"+this+"/system@a-1-1.journal", "c")
	put("run/occu-journal/sync.state", "LAST_SYNC=1\n")
	old := system.USBStickProps
	system.USBStickProps = func(_ system.Root, dev string) map[string]string {
		if dev == "/dev/sdb1" {
			return map[string]string{"ID_FS_LABEL": "LOGSTICK"}
		}
		return nil
	}
	t.Cleanup(func() { system.USBStickProps = old })

	calls := 0
	run := func(context.Context, string, ...string) ([]byte, error) {
		calls++
		return []byte(`[{"index":0,"boot_id":"` + this + `","first_entry":1757660460000000,"last_entry":1757692800000000}]`), nil
	}
	r := system.Root(root)
	api := &SystemAPI{Root: r, Journal: &system.JournalLog{Root: r, Run: run}}
	if _, err := api.journalBoots(context.Background()); err != nil || calls != 1 {
		t.Fatalf("first: %v %d", err, calls)
	}
	api.bootList.at = time.Now().Add(-time.Hour) // long past the 30 s
	boots, err := api.journalBoots(context.Background())
	if err != nil || calls != 1 {
		t.Errorf("kept past the TTL: %v %d calls", err, calls)
	}
	if last, err := time.Parse(time.RFC3339, boots[0].Last); err != nil || time.Since(last) > time.Minute {
		t.Errorf("the running boot lasts until now: %q", boots[0].Last)
	}
	if api.bootList.boots[0].Last != time.UnixMicro(1757692800000000).Format(time.RFC3339) {
		t.Errorf("the kept list was changed: %q", api.bootList.boots[0].Last)
	}
	// a copy: read again
	put("run/occu-journal/sync.state", "LAST_SYNC=12\n")
	if _, err := api.journalBoots(context.Background()); err != nil || calls != 2 {
		t.Errorf("after a copy: %v %d calls", err, calls)
	}
}
