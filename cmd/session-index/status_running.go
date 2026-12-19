package main

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/wamra/session-index/internal/filelock"
	"github.com/wamra/session-index/internal/store"
)

// statusRunning is one job that holds a run lock of the archive right now.
// Since is left out: the lock files carry no start time.
type statusRunning struct {
	Job   string `json:"job"`
	Since string `json:"since,omitempty"`
}

// runLocks lists the run locks of the archive at db: the job each one stands for.
func runLocks(db string) []struct{ job, path string } {
	dir := filepath.Dir(db)
	return []struct{ job, path string }{
		{"embed", filepath.Join(dir, "embed.lock")},
		{"summarize", filepath.Join(dir, "summarize.lock")},
		{"publish", filepath.Join(dir, "publish.lock")},
		{"publish-wait", filepath.Join(dir, "publish-wait.lock")},
		{"encrypt", store.MarkerPath(db)},
		{"fts-rebuild", store.FTSRebuildLockPath(db)},
		{"vec-convert", store.VecConvertLockPath(db)},
	}
}

// runningJobs probes each run lock without blocking: a lock another process
// holds means its job is running. Only lock files that exist are probed (a
// probe never creates one), and a probe takes the lock for an instant at most.
// The result is never nil.
func runningJobs(db string) []statusRunning {
	out := []statusRunning{}
	for _, l := range runLocks(db) {
		if _, err := os.Stat(l.path); err != nil {
			continue
		}
		lk, err := filelock.Try(l.path)
		switch {
		case errors.Is(err, filelock.ErrLocked):
			out = append(out, statusRunning{Job: l.job})
		case err == nil:
			lk.Release()
		}
	}
	return out
}
