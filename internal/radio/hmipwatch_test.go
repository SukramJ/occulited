package radio

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

// openccu-lite task 517: hmipserver restarted after Cycles checks at its thread limit, once per
// climb; not running, no limit and a failed show restart nothing.
func TestHMIPTasksWatch(t *testing.T) {
	pid, tasks, max := 100, uint64(90), uint64(1000)
	var showErr error
	restarts := 0
	var restartErr error
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	w := &HMIPTasksWatch{Now: func() time.Time { return now },
		Show:    func(context.Context) (int, uint64, uint64, error) { return pid, tasks, max, showErr },
		Restart: func(context.Context) error { restarts++; return restartErr }}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	step := func(n int) {
		for i := 0; i < n; i++ {
			now = now.Add(time.Minute)
			w.step(context.Background(), log)
		}
	}
	step(10)
	if restarts != 0 {
		t.Fatalf("normal: %d", restarts)
	}
	// at the limit: four checks are not enough, the fifth restarts
	tasks = 950
	step(4)
	if restarts != 0 {
		t.Fatalf("before the fifth check: %d", restarts)
	}
	step(1)
	if restarts != 1 {
		t.Fatalf("fifth check: %d", restarts)
	}
	if last, n := w.Last(); last == nil || n != 1 || last.Tasks != 950 || last.Max != 1000 || !last.At.Equal(now) {
		t.Fatalf("last: %+v %d", last, n)
	}
	// it comes back at the limit (TasksMax set too low): no loop
	step(20)
	if restarts != 1 {
		t.Fatalf("restart loop: %d", restarts)
	}
	// below again, then a new climb: a new restart; a dip in between starts the count anew
	tasks = 100
	step(1)
	tasks = 999
	step(3)
	tasks = 100
	step(1)
	tasks = 999
	step(4)
	if restarts != 1 {
		t.Fatalf("a dip did not reset the count: %d", restarts)
	}
	step(1)
	if restarts != 2 {
		t.Fatalf("second climb: %d", restarts)
	}
	// a failed restart is kept for the notice
	tasks = 10
	step(1)
	tasks, restartErr = 999, errors.New("refused")
	step(5)
	if last, _ := w.Last(); restarts != 3 || last.Err != "refused" {
		t.Fatalf("failed restart: %d %+v", restarts, last)
	}
	// not running, no limit, no accounting, an error: nothing, and the count starts anew
	restartErr = nil
	for _, c := range []struct {
		pid        int
		tasks, max uint64
		err        error
	}{{0, 999, 1000, nil}, {100, 999, 0, nil}, {100, 0, 1000, nil}, {100, 999, 1000, errors.New("dbus")}} {
		pid, tasks, max, showErr = c.pid, c.tasks, c.max, c.err
		step(10)
	}
	if restarts != 3 {
		t.Fatalf("restarted without a usable answer: %d", restarts)
	}
	// defaults
	d := &HMIPTasksWatch{}
	if d.every() != time.Minute || d.limit() != 0.95 || d.cycles() != 5 {
		t.Errorf("defaults: %v %v %v", d.every(), d.limit(), d.cycles())
	}
	d.step(context.Background(), log) // no Show: nothing
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.Run(ctx)
}
