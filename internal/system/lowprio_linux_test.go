package system

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// threadPrio is the calling thread's nice value and I/O priority (ioprio_get).
func threadPrio(t *testing.T) (nice int, ioprio int) {
	t.Helper()
	tid := unix.Gettid()
	// the raw getpriority syscall answers 20 - nice
	p, err := unix.Getpriority(unix.PRIO_PROCESS, tid)
	if err != nil {
		t.Fatal(err)
	}
	r, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, ioprioWhoProcess, uintptr(tid), 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	return 20 - p, int(r)
}

// openccu-lite B-373: fn runs on a thread at nice 19 in the idle I/O class; the caller's thread
// keeps its priority; the result, the error and a panic come back
func TestLowPriority(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	before, beforeIO := threadPrio(t)

	type prio struct{ nice, io int }
	got, err := LowPriority(func() (prio, error) {
		n, io := threadPrio(t)
		return prio{n, io}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.nice != lowNice {
		t.Errorf("nice inside: %d, want %d", got.nice, lowNice)
	}
	if got.io != ioprioIdle {
		t.Errorf("ioprio inside: %#x, want %#x (idle)", got.io, ioprioIdle)
	}
	if n, io := threadPrio(t); n != before || io != beforeIO {
		t.Errorf("the caller's thread changed: nice %d -> %d, ioprio %#x -> %#x", before, n, beforeIO, io)
	}

	boom := errors.New("boom")
	if v, err := LowPriority(func() (int, error) { return 7, boom }); v != 7 || !errors.Is(err, boom) {
		t.Errorf("result: %d %v", v, err)
	}

	defer func() {
		if p := recover(); p == nil {
			t.Error("a panic in fn did not reach the caller")
		}
	}()
	_, _ = LowPriority(func() (int, error) { panic("inside") })
}

// a restore upload is written back a chunk at a time and nothing of it is lost
func TestGentleWriter(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "x"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data := make([]byte, 2*gentleChunk+12345)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	g := &gentleWriter{f: f}
	var steps []int64
	for off := 0; off < len(data); off += 1 << 20 {
		end := min(off+1<<20, len(data))
		if _, err := g.Write(data[off:end]); err != nil {
			t.Fatal(err)
		}
		if len(steps) == 0 || steps[len(steps)-1] != g.synced {
			steps = append(steps, g.synced)
		}
	}
	// the write-back of a chunk starts when it is full and is waited for one chunk later
	if g.started != 2*gentleChunk || g.synced != gentleChunk {
		t.Errorf("during the copy: started %d, synced %d; want %d, %d", g.started, g.synced, 2*gentleChunk, gentleChunk)
	}
	if len(steps) != 2 { // 0, one chunk
		t.Errorf("write-back steps: %v", steps)
	}
	g.settle()
	if g.synced != int64(len(data)) {
		t.Errorf("after settle: %d of %d", g.synced, len(data))
	}
	got, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Error("the file differs from what was written")
	}
}

// the restore upload's staging goes through the gentle path on a lowered thread
func TestStageFileGently(t *testing.T) {
	r := Root(t.TempDir())
	calls := 0
	old := lowerThread
	lowerThread = func() { calls++; old() }
	t.Cleanup(func() { lowerThread = old })
	data := bytes.Repeat([]byte("sbk"), gentleChunk/2)
	path, n, err := stageFileGently(r, "restore-x.sbk.part", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(data)) || calls != 1 {
		t.Errorf("n %d, lowered %d times", n, calls)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Error("the staged file differs")
	}
}
