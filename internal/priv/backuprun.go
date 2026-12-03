package priv

import (
	"os"
)

// occulited B-146: createBackup.sh tars and gzips all of /usr/local and then reads the archive
// four more times (gzip -t, the tar listing, the signature, the checksums) before it copies it into
// the .sbk. The helper ran it at the daemon's own priority, on the disk that holds the journal and
// the services' state; with gigabytes outside .nobackup a 2 GB VM froze until its hardware
// watchdog reset it. The helper now runs the script in a transient unit of its own at the lowest
// priority systemd gives: idle I/O class, nice 19, CPUWeight=idle - everything else on the system
// goes first, the backup takes what is left - and with a memory ceiling, so the archive's page
// cache is reclaimed inside the unit instead of pushing the services' working sets out.
// Off a systemd box (upstream's OCI image) the script runs as before.
//
// openccu-lite B-373: restoreBackup.sh gets the same unit. Its check (-c) and its staging unpack
// the whole .sbk into /usr/local/tmp, hash it and let crypttool read the inner archive; a 1.3 GB
// backup's check held the ova's I/O "full" pressure at 95-97 % and once ended in a hardware
// watchdog reset.

// backupScript is the program the helper runs this way.
const backupScript = "/bin/createBackup.sh"

// restoreScript is the other one, in a unit of its own name.
const restoreScript = "/bin/restoreBackup.sh"

// backupSystemdRun and backupSystemdDir are the hooks' (backuphook.go).

// backupUnit is the transient unit's name: fixed, so a second script cannot start beside one that
// still runs (systemd refuses the name) - the daemon's job already keeps one at a time.
const backupUnit = "occulite-backup-script"

// restoreUnit is restoreScript's: a check or a staging beside a backup is not refused for the name.
const restoreUnit = "occulite-restore-script"

// backupMemoryHigh is the unit's memory.high: above it the kernel reclaims the unit's own pages
// (the archive's page cache, clean or written back) before anything else's.
const backupMemoryHigh = "256M"

// backupScriptCommand is the command line the helper runs for name and args: the script inside its
// low-priority unit, anything else unchanged.
func backupScriptCommand(name string, args []string) (string, []string) {
	var unit string
	switch name {
	case backupScript:
		unit = backupUnit
	case restoreScript:
		unit = restoreUnit
	default:
		return name, args
	}
	if _, err := os.Stat(backupSystemdDir); err != nil {
		return name, args
	}
	full := []string{"--wait", "--pipe", "--collect", "--quiet", "--unit=" + unit,
		"-p", "IOSchedulingClass=idle", "-p", "Nice=19", "-p", "CPUWeight=idle",
		"-p", "MemoryHigh=" + backupMemoryHigh,
		"-p", "WorkingDirectory=/",
		"--", name}
	return backupSystemdRun, append(full, args...)
}
