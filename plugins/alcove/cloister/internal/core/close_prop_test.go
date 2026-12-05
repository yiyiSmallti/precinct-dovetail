package core

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// [N29 0f56bb3 #48] Close waits for the background work in flight, which
// writes into DataDir, and nothing new starts once it began: whatever the
// mix of slow and quick jobs, and jobs spawned while closing, every job that
// ran had finished when Close returned, and none starts after.
func TestProp_CloseWaitsForBackgroundWork(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		delays := rapid.SliceOfN(rapid.IntRange(0, 15), 1, 8).Draw(t, "jobDelaysMs")
		lateJobs := rapid.IntRange(0, 3).Draw(t, "spawnedWhileClosing")
		dir, err := os.MkdirTemp("", "closeprop")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		c, err := New(Config{DataDir: filepath.Join(dir, "c"), LinkFile: filepath.Join(dir, "l.json")}, newFakeHost())
		if err != nil {
			t.Fatal(err)
		}
		var running, finished, startedAfter atomic.Int32
		var closed atomic.Bool
		job := func(d time.Duration) func() {
			return func() {
				if closed.Load() {
					startedAfter.Add(1)
				}
				running.Add(1)
				time.Sleep(d)
				os.WriteFile(filepath.Join(c.cfg.DataDir, "bg.tmp"), []byte("x"), 0o600)
				running.Add(-1)
				finished.Add(1)
			}
		}
		for _, d := range delays {
			c.spawn(job(time.Duration(d) * time.Millisecond))
		}
		done := make(chan struct{})
		go func() {
			for i := 0; i < lateJobs; i++ {
				c.spawn(job(time.Millisecond))
			}
			close(done)
		}()
		c.Close()
		closed.Store(true)
		if n := running.Load(); n != 0 {
			t.Fatalf("Close returned with %d background jobs still running", n)
		}
		<-done
		// Work that a late callback (a push answer, a timer) tries to start
		// once Close has returned.
		for i, n := 0, rapid.IntRange(0, 2).Draw(t, "spawnedAfterClose"); i < n; i++ {
			c.spawn(job(time.Millisecond))
		}
		time.Sleep(20 * time.Millisecond)
		if n := startedAfter.Load(); n != 0 {
			t.Fatalf("%d jobs started after Close returned", n)
		}
		if f := finished.Load(); int(f) < len(delays) {
			t.Fatalf("only %d of %d jobs spawned before Close ran", f, len(delays))
		}
	})
}
