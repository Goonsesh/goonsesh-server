package api

import (
	"context"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/pkg/logger"
)

// What the setup does in the background: fetching a library over the network and setting up again
// take minutes, longer than a window's request may wait. The window asks /state how it goes, can
// stop it, and is told there when it did not work.
type goonseshSetupRun struct {
	mu          sync.Mutex
	running     bool
	stopping    bool
	held        bool // a part that has to finish: half of it is no library
	description string
	progress    float64 // 0..1, or -1 when unknown
	cancel      context.CancelFunc
	done        chan struct{}
	failed      string // why the last one did not work, until the next try
}

var goonseshSetupWork = &goonseshSetupRun{}

// start runs the work, false when one runs already. An error is kept for the window, unless the
// member stopped it themselves.
func (w *goonseshSetupRun) start(description string, run func(ctx context.Context) error) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running {
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.running, w.stopping, w.held, w.failed = true, false, false, ""
	w.description, w.progress = description, -1
	w.cancel, w.done = cancel, make(chan struct{})
	done := w.done
	go func() {
		err := run(ctx)
		cancel()
		w.mu.Lock()
		if err != nil {
			logger.Warnf("[goonsesh] setup: %v", err)
			if !w.stopping {
				w.failed = err.Error()
			}
		}
		w.running, w.description = false, ""
		w.mu.Unlock()
		close(done)
	}()
	return true
}

// say is what the window shows while it runs.
func (w *goonseshSetupRun) say(description string, progress float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running {
		w.description, w.progress = description, progress
	}
}

// holdOn marks a part that cannot be stopped halfway (the library being updated or switched).
func (w *goonseshSetupRun) holdOn(held bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held = held
}

func (w *goonseshSetupRun) stoppable() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running && !w.held
}

// stop ends the work and waits for it, false when nothing ran or it cannot be stopped now.
func (w *goonseshSetupRun) stop() bool {
	w.mu.Lock()
	if !w.running || w.held {
		w.mu.Unlock()
		return false
	}
	w.stopping = true
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
	return true
}

func (w *goonseshSetupRun) job() *setupJob {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.running || w.description == "" {
		return nil
	}
	return &setupJob{Description: w.description, Progress: w.progress}
}

func (w *goonseshSetupRun) active() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

func (w *goonseshSetupRun) failure() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed
}

func (w *goonseshSetupRun) forgetFailure() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failed = ""
}

// stopGoonseshLibraryWork ends everything the library is doing (the scan, what it makes for the
// videos, a clean-up) and waits until it has: what comes next changes the folders or the library
// itself. Stash's jobs end between two files, so a large one takes a moment.
func stopGoonseshLibraryWork(ctx context.Context, mgr *manager.Manager) bool {
	goonseshBoard.stop(mgr)
	mgr.JobManager.CancelAll()
	until := time.Now().Add(90 * time.Second)
	for time.Now().Before(until) && ctx.Err() == nil {
		goonseshBoard.mu.Lock()
		running := goonseshBoard.running
		goonseshBoard.mu.Unlock()
		if !running && len(mgr.JobManager.GetQueue()) == 0 {
			return true
		}
		// A step that was about to start queues its job after the cancelling above.
		mgr.JobManager.CancelAll()
		time.Sleep(200 * time.Millisecond)
	}
	return false
}
