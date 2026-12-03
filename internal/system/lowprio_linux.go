package system

import (
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// openccu-lite B-373: a restore upload's work - the stream decrypted and written into
// /usr/local/tmp, the archive walked for its report and its radio data - ran at the daemon's own
// priority. With a 1.3 GB backup on the ova (2 GB, i6300ESB, RuntimeWatchdogSec=10s) the I/O
// "full" pressure stayed at 95-97 % for the whole check, and one upload of three ended in a
// hardware watchdog reset. The backup side runs its script at the lowest priority since occulited
// B-146; the restore's own Go work now does the same: on an OS thread of its own at nice 19 and in
// the idle I/O class, and a restore upload is written back in small steps instead of piling up
// dirty pages that the kernel then writes out all at once.

// ioprioIdle is IOPRIO_PRIO_VALUE(IOPRIO_CLASS_IDLE, 0); ioprioWhoProcess is IOPRIO_WHO_PROCESS,
// which on Linux names a thread when given a thread id.
const (
	ioprioIdle       = 3 << 13
	ioprioWhoProcess = 1
	lowNice          = 19
)

// lowerThread is the hook that lowers the calling OS thread (tests count the calls).
var lowerThread = func() {
	tid := unix.Gettid()
	_ = unix.Setpriority(unix.PRIO_PROCESS, tid, lowNice)
	_, _, _ = unix.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(tid), ioprioIdle)
}

// LowPriority runs fn on an OS thread of its own at nice 19 and in the idle I/O class and returns
// its result. The goroutine never unlocks the thread, so the Go runtime ends the thread with it
// instead of handing a lowered thread to other goroutines. A panic in fn panics the caller.
func LowPriority[T any](fn func() (T, error)) (T, error) {
	type result struct {
		v     T
		err   error
		panic any
	}
	ch := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		var res result
		defer func() {
			if p := recover(); p != nil {
				res.panic = p
			}
			ch <- res
		}()
		lowerThread()
		res.v, res.err = fn()
	}()
	res := <-ch
	if res.panic != nil {
		panic(fmt.Sprintf("low priority: %v", res.panic))
	}
	return res.v, res.err
}

// gentleChunk is how much a gentleWriter lets pile up before it writes it back.
const gentleChunk = 8 << 20

// gentleWriter writes to f and keeps at most two chunks of it dirty: every gentleChunk bytes it
// starts the write-back of the new chunk and waits for the one before (written back meanwhile, so
// the copy and the disk overlap). A large restore upload so never piles up dirty pages, which an
// fsync elsewhere on the userfs (the ext4 journal commit) waited for up to 40 s in QEMU, behind
// which PID 1's own reads queued. The clean pages stay cached: the check reads the file three more
// times right after (the report, the radio data, restoreBackup.sh -c), and clean pages are
// reclaimed at once when the services need the memory. Called on a LowPriority thread, the
// write-back is issued at that thread's I/O class. Best effort: a failed sync_file_range changes
// nothing but the pace.
type gentleWriter struct {
	f       *os.File
	off     int64
	started int64 // write-back started up to here
	synced  int64 // written back up to here
}

func (g *gentleWriter) Write(p []byte) (int, error) {
	n, err := g.f.Write(p)
	g.off += int64(n)
	if err == nil && g.off-g.started >= gentleChunk {
		fd := int(g.f.Fd())
		_ = unix.SyncFileRange(fd, g.started, g.off-g.started, unix.SYNC_FILE_RANGE_WRITE)
		g.wait(fd, g.started)
		g.started = g.off
	}
	return n, err
}

// wait waits for the write-back up to end.
func (g *gentleWriter) wait(fd int, end int64) {
	if end <= g.synced {
		return
	}
	_ = unix.SyncFileRange(fd, g.synced, end-g.synced, unix.SYNC_FILE_RANGE_WAIT_BEFORE|unix.SYNC_FILE_RANGE_WRITE|unix.SYNC_FILE_RANGE_WAIT_AFTER)
	g.synced = end
}

// settle writes back everything written so far and waits for it.
func (g *gentleWriter) settle() {
	g.wait(int(g.f.Fd()), g.off)
	g.started = g.off
}
