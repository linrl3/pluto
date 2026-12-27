package pluto_test

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/linrl3/pluto"
)

func newManager(t *testing.T, plugins ...pluto.Plugin) *pluto.Manager {
	t.Helper()
	m, err := pluto.New(pluto.Config{Plugins: plugins}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

func await(t *testing.T, m *pluto.Manager, name string, ready func(pluto.PluginStatus) bool) pluto.PluginStatus {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for {
		rows, err := m.Status(name)
		if err != nil || len(rows) != 1 {
			t.Fatalf("Status(%q) = %v, %v", name, rows, err)
		}
		if ready(rows[0]) {
			return rows[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q: %+v", name, rows[0])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStartAllAndSnapshots(t *testing.T) {
	off := false
	cmd := []string{"/bin/sh", "-c"}
	jobs := []pluto.Job{{Type: "startup", Args: []string{"exit 0"}}}
	m := newManager(t,
		pluto.Plugin{Name: "first", Command: cmd, Jobs: jobs},
		pluto.Plugin{Name: "manual", Command: cmd, Jobs: jobs, AutoStart: &off},
		pluto.Plugin{Name: "disabled", Command: cmd, Jobs: jobs, Enable: &off},
	)
	// The caller can reuse all configuration storage after New returns.
	off, cmd[0], jobs[0].Args[0] = true, "./missing", "exit 1"
	if err := m.StartAll(); err != nil {
		t.Fatal(err)
	}
	complete := func(s pluto.PluginStatus) bool { return s.Status == "completed" }
	first := await(t, m, "first", complete)
	if first.LastStart == nil || first.Jobs[0].LastStart == nil {
		t.Fatal("missing start time")
	}
	*first.LastStart, *first.Jobs[0].LastStart = time.Time{}, time.Time{}
	first.Jobs[0].Status = "changed"
	rows, err := m.Status("")
	if err != nil || len(rows) != 3 || rows[0].LastStart.IsZero() ||
		rows[0].Jobs[0].LastStart.IsZero() || rows[0].Jobs[0].Status != "completed" ||
		rows[1].Status != "stopped" || rows[2].Status != "disabled" {
		t.Fatalf("unexpected snapshots: %+v, %v", rows, err)
	}
	for _, name := range []string{"manual", "disabled", "first"} {
		if err := m.Start(name); err != nil {
			t.Fatal(err)
		}
		await(t, m, name, complete)
	}
	_, err = m.Status("absent")
	for _, e := range []error{err, m.Start("absent"), m.Stop("absent")} {
		if !errors.Is(e, pluto.ErrNotFound) {
			t.Fatalf("unknown plugin error = %v", e)
		}
	}
}

func TestRetryStopsAfterRecovery(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The first invocation fails. Subsequent attempts succeed.
	m := newManager(t, pluto.Plugin{
		Name: "retry", Dir: dir,
		Command: []string{"/bin/sh", "-c", `echo run >> attempts; test -f seen || { touch seen; exit 7; }`},
		Jobs:    []pluto.Job{{Type: "startup", RestartMode: "on-failure", RestartIntervalSec: 1}},
	})
	if err := m.StartAll(); err != nil {
		t.Fatal(err)
	}
	s := await(t, m, "retry", func(s pluto.PluginStatus) bool { return s.Status == "completed" })
	data, err := os.ReadFile(filepath.Join(dir, "attempts"))
	if err != nil || string(data) != "run\nrun\n" || s.Jobs[0].LastResult != "success" {
		t.Fatalf("attempts = %q, %v, status = %+v", data, err, s)
	}
}

func TestTimeoutAndManualRetry(t *testing.T) {
	t.Parallel()
	m := newManager(t, pluto.Plugin{
		Name: "slow", Dir: t.TempDir(),
		Command: []string{"/bin/sh", "-c", `test -f seen || { touch seen; exec sleep 30; }`},
		Jobs:    []pluto.Job{{Type: "startup", TimeoutSec: 1}},
	})
	for _, want := range []struct{ status, result string }{{"failed", "timeout"}, {"completed", "success"}} {
		if err := m.Start("slow"); err != nil {
			t.Fatal(err)
		}
		s := await(t, m, "slow", func(s pluto.PluginStatus) bool { return s.Status == want.status })
		if s.Jobs[0].LastResult != want.result {
			t.Fatalf("got %+v, want %s", s, want.result)
		}
	}
}

func TestEqualRandomBoundsAndCancelLongWait(t *testing.T) {
	t.Parallel()
	m := newManager(t, pluto.Plugin{
		Name: "periodic", Command: []string{"/bin/echo"},
		Jobs: []pluto.Job{
			{Type: "random", Intervals: []int{1, 1}},
			{Type: "random", Intervals: []int{600, 600}},
			{Type: "cron", Intervals: []int{1}},
			{Type: "startup", RestartMode: "always", RestartIntervalSec: 600},
		},
	})
	if err := m.StartAll(); err != nil {
		t.Fatal(err)
	}
	await(t, m, "periodic", func(s pluto.PluginStatus) bool {
		return s.Jobs[0].LastResult == "success" && s.Jobs[2].LastResult == "success" && s.Jobs[3].LastResult == "success"
	})
	done := make(chan error, 1)
	go func() { done <- m.Stop("periodic") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stop blocked on a long delay")
	}
	s := await(t, m, "periodic", func(s pluto.PluginStatus) bool { return s.Status == "stopped" })
	if s.Jobs[1].LastStart != nil {
		t.Fatal("stopping launched a pending job")
	}
}

func TestConcurrentLifecycle(t *testing.T) {
	m := newManager(t, pluto.Plugin{Name: "a", Command: []string{"/bin/echo"},
		Jobs: []pluto.Job{{Type: "cron", Intervals: []int{600}}}})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				if err := m.Start("a"); err != nil {
					return // Another goroutine may have closed the manager.
				}
				if _, err := m.Status("a"); err != nil {
					t.Error(err)
				}
				if err := m.Stop("a"); err != nil {
					return
				}
			}
			m.Close()
		}()
	}
	wg.Wait()
	if m.StartAll() == nil || m.Start("a") == nil || m.Stop("a") == nil {
		t.Fatal("closed manager accepted a lifecycle change")
	}
}
