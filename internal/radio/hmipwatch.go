package radio

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// HMIPTasksWatch restarts hmipserver before it runs out of threads (openccu-lite task 517,
// upstream OpenCCU #4614). HMIPServer.jar before build 6182 (1.5.2-SNAPSHOT of 2026-11-19) kept
// one java.net.http.HttpClient - one thread and two descriptors - per XML-RPC init
// (OpenCCU-Base#36); a client that registers again and again grew the process until it stopped
// answering while its ports still accepted connections. Upstream's monit restarts it at 98 % of
// its descriptor limit. On openccu-lite the descriptors are not what runs out: the JVM raises its
// soft limit to systemd's hard one (524288), while the unit's TasksMax (15 % of the kernel's
// threads-max: about 1075 on a 2 GB VM, 4017 on a 4 GB Pi 4) caps the threads - so the watch
// compares the unit's TasksCurrent with its TasksMax, every Every, and restarts the unit when it
// stood at Limit or above for Cycles checks in a row. Once per climb: a restart counts as done
// until the unit was below the limit again, so a unit that comes back at the limit (a TasksMax set
// too low by hand) is not restarted in a loop. The leak is fixed in the jars openccu-lite ships
// since 2.0.0-beta.9; this is the safety net for the next one.
type HMIPTasksWatch struct {
	// Every is the check interval; 0 = 60 s.
	Every time.Duration
	// Limit is the share of TasksMax that counts as exhausted; 0 = 0.95.
	Limit float64
	// Cycles is how many checks in a row at the limit restart the unit; 0 = 5.
	Cycles int
	// Show answers hmipserver.service's MainPID, TasksCurrent and TasksMax (0: not running, or no
	// limit / no accounting).
	Show func(ctx context.Context) (pid int, tasks, max uint64, err error)
	// Restart restarts hmipserver.service.
	Restart func(ctx context.Context) error
	Log     *slog.Logger
	// Now is the clock; nil = time.Now.
	Now func() time.Time

	mu       sync.Mutex
	over     int
	done     bool
	restarts int
	last     *HMIPTasksRestart
}

// HMIPTasksRestart is the watch's last restart, for the Status page.
type HMIPTasksRestart struct {
	At    time.Time `json:"at"`
	Tasks uint64    `json:"tasks"`
	Max   uint64    `json:"max"`
	Err   string    `json:"error,omitempty"`
}

// HMIPTasksNotice is how long the Status page says that the watch restarted hmipserver.
const HMIPTasksNotice = 24 * time.Hour

func (w *HMIPTasksWatch) every() time.Duration {
	if w.Every > 0 {
		return w.Every
	}
	return time.Minute
}

func (w *HMIPTasksWatch) limit() float64 {
	if w.Limit > 0 {
		return w.Limit
	}
	return 0.95
}

func (w *HMIPTasksWatch) cycles() int {
	if w.Cycles > 0 {
		return w.Cycles
	}
	return 5
}

func (w *HMIPTasksWatch) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Last is the last restart and how many there were since occulited started.
func (w *HMIPTasksWatch) Last() (*HMIPTasksRestart, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last == nil {
		return nil, w.restarts
	}
	c := *w.last
	return &c, w.restarts
}

// step is one check.
func (w *HMIPTasksWatch) step(ctx context.Context, log *slog.Logger) {
	if w.Show == nil {
		return
	}
	pid, tasks, max, err := w.Show(ctx)
	w.mu.Lock()
	if err != nil || pid <= 0 || max == 0 || tasks == 0 {
		// not running, no limit or no accounting: nothing to compare, and a new start is a new climb
		w.over, w.done = 0, false
		w.mu.Unlock()
		return
	}
	if float64(tasks) < w.limit()*float64(max) {
		w.over, w.done = 0, false
		w.mu.Unlock()
		return
	}
	w.over++
	if w.over == 1 {
		log.Warn("radio: hmipserver is near its thread limit", "tasks", tasks, "max", max, "pid", pid)
	}
	if w.done || w.over < w.cycles() || w.Restart == nil {
		w.mu.Unlock()
		return
	}
	w.done = true
	w.restarts++
	r := &HMIPTasksRestart{At: w.now().UTC(), Tasks: tasks, Max: max}
	w.last = r
	w.mu.Unlock()
	log.Warn("radio: hmipserver stood at its thread limit for several minutes (a client's registrations it does not release?) - restarting it before it stops answering",
		"tasks", tasks, "max", max, "pid", pid, "checks", w.cycles())
	if err := w.Restart(ctx); err != nil {
		w.mu.Lock()
		r.Err = err.Error()
		w.mu.Unlock()
		log.Warn("radio: restarting hmipserver failed", "err", err)
	}
}

// Run checks until ctx ends.
func (w *HMIPTasksWatch) Run(ctx context.Context) {
	log := w.Log
	if log == nil {
		log = slog.Default()
	}
	t := time.NewTicker(w.every())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.step(ctx, log)
		}
	}
}
