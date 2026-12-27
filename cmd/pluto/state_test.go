package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/linrl3/pluto"
)

func testConfig() pluto.Config {
	return pluto.Config{Plugins: []pluto.Plugin{{
		Name: "test", Command: []string{"echo", "private-argument"},
		Jobs: []pluto.Job{{Type: "cron", Intervals: []int{60}}},
	}}}
}

func TestSwitches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.state.json")
	cfg := testConfig()
	start := func(path string, want string) *agent {
		t.Helper()
		a, err := newAgent(cfg, path, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		if err := a.StartAll(); err != nil {
			t.Fatal(err)
		}
		rows, err := a.Status("test")
		if err != nil || rows[0].Status != want {
			t.Fatalf("want %s, got %v (%v)", want, rows, err)
		}
		return a
	}

	a := start(path, "running")
	if err := a.Stop("test"); err != nil {
		t.Fatal(err)
	}
	a.Close()
	mode, err := os.Stat(path)
	if err != nil || mode.Mode().Perm() != 0600 {
		t.Fatalf("expected private state: %v, %v", mode, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte("private-argument")) {
		t.Fatalf("state must omit arguments: %v", err)
	}

	start("", "running").Close() // ephemeral
	start(path, "disabled").Close()
	if cfg.Plugins[0].Enable != nil {
		t.Fatal("loading saved switches mutated the caller's config")
	}
	cfg.Plugins[0].Jobs[0].Intervals[0] = 30
	start(path, "running").Close()
	cfg.Plugins[0].Jobs[0].Intervals[0] = 60
	b := start(path, "disabled")
	if err := b.Start("test"); err != nil {
		t.Fatal(err)
	}
	b.Close()
	start(path, "running").Close()
}

func TestStateErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "switches")
	a, err := newAgent(testConfig(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.StartAll(); err != nil {
		t.Fatal(err)
	}
	// Simulate a rename failure even when tests run as a privileged user.
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.Stop("test"); err == nil {
		t.Fatal("unsaved change was accepted")
	}
	if rows, err := a.Status("test"); err != nil || rows[0].Status != "running" || len(a.state.Enabled) != 0 {
		t.Fatalf("failed change affected runtime state: %v, %v", rows, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newAgent(testConfig(), path, nil); err == nil {
		t.Fatal("invalid state silently accepted")
	}
}
