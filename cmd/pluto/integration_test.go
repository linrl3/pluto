package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/linrl3/pluto"
)

func TestCLILifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the CLI")
	}
	// Keep the Unix socket path short even on macOS.
	dir, err := os.MkdirTemp("/tmp", "pluto-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "pluto")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	runs := filepath.Join(dir, "runs")
	config := fmt.Sprintf(`plugins:
  - name: sample
    command: ["/bin/sh", "-c", "echo $$ >> %s; exec sleep 30"]
    jobs: [{type: startup}]
`, runs)
	if err := os.WriteFile(filepath.Join(dir, "test.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	socket := filepath.Join(dir, "agent.sock")
	command := func(args ...string) *exec.Cmd {
		if args[0] != "check" {
			args = append(args, "--socket", socket)
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		return cmd
	}
	run := func(args ...string) []byte {
		t.Helper()
		out, err := command(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return out
	}
	run("check", "-c", "test.yaml")
	server := command("server", "-c", "test.yaml")
	var logs bytes.Buffer
	server.Stdout, server.Stderr = &logs, &logs
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if server.ProcessState == nil {
			server.Process.Signal(syscall.SIGTERM)
			server.Wait()
		}
		if t.Failed() {
			t.Log(logs.String())
		}
	}()

	waitPID := func(count int) int {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			b, _ := os.ReadFile(runs)
			pids := strings.Fields(string(b))
			if len(pids) > count {
				t.Fatalf("unexpected extra runs: %v", pids)
			}
			if len(pids) == count {
				if pid, err := strconv.Atoi(pids[count-1]); err == nil && pid > 0 {
					return pid
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("expected %d runs", count)
		return 0
	}
	first := waitPID(1)
	for _, args := range [][]string{{"server", "-c", "test.yaml"}, {"start", "-p", "missing"}} {
		if err := command(args...).Run(); ctx.Err() != nil || err == nil {
			t.Fatalf("%v should fail promptly, got %v", args, err)
		}
	}
	run("ping")
	run("start", "-p", "sample")
	for _, action := range []string{"list", "listjob"} {
		out := run(action, "--json", "-p", "sample")
		var rows []pluto.PluginStatus
		if err := json.Unmarshal(out, &rows); err != nil || len(rows) != 1 || rows[0].Name != "sample" {
			t.Fatalf("%s: unexpected response %s", action, out)
		}
		if action == "listjob" && (len(rows[0].Jobs) != 1 || rows[0].Jobs[0].Status != "running") {
			t.Fatalf("expected one running job, got %s", out)
		}
	}
	if waitPID(1) != first || syscall.Kill(first, 0) != nil {
		t.Fatal("original job was replaced or stopped")
	}
	run("stop", "-p", "sample")
	if err := syscall.Kill(first, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("job still present after stop: %v", err)
	}
	run("start", "-p", "sample")
	second := waitPID(2)
	if err := server.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := server.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(second, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("job still present after shutdown: %v", err)
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present after shutdown: %v", err)
	}
}
