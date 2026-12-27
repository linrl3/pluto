package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunCommand(t *testing.T) {
	dir := t.TempDir()
	const arg = "literal $(echo unsafe) ; *"
	const script = `printf '%s' "$1" >out; printf 'stdout text'; printf 'stderr text' >&2; exit 7`
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	err := Run(context.Background(), dir, "", []string{"sh", "-c", script, "test", arg}, logger)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("exit = %v, want status 7", err)
	}
	if data, err := os.ReadFile(dir + "/out"); err != nil || string(data) != arg {
		t.Fatalf("literal argument = %q, error = %v", data, err)
	}
	if strings.Contains(log.String(), arg) {
		t.Fatal("logged command arguments")
	}
	streams := readStreams(t, log.Bytes())
	if streams["stdout"] != "stdout text" || streams["stderr"] != "stderr text" {
		t.Fatalf("unexpected output: %v", streams)
	}
}

func TestLongLine(t *testing.T) {
	var log bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	argv := []string{"/bin/sh", "-c", `printf '%131072s\nafter\n' x; printf 'other\n' >&2`}
	if err := Run(ctx, "", "", argv, slog.New(slog.NewJSONHandler(&log, nil))); err != nil {
		t.Fatal(err)
	}
	streams := readStreams(t, log.Bytes())
	if streams["stdout"] != strings.Repeat(" ", 131071)+"xafter" || streams["stderr"] != "other" {
		t.Fatal("long line truncated or lost subsequent output")
	}
}

func readStreams(t *testing.T, data []byte) map[string]string {
	t.Helper()
	streams := make(map[string]string)
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var record struct{ Stream, Msg string }
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		if len(record.Msg) > lineSize {
			t.Fatalf("oversized log record: %d bytes", len(record.Msg))
		}
		streams[record.Stream] += record.Msg
	}
	return streams
}

func TestCancellationAndStartFailure(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, dir, "", []string{"/bin/sh", "-c", "echo started >marker"}, nil); err != context.Canceled {
		t.Fatalf("canceled run = %v", err)
	}
	if _, err := os.Stat(dir + "/marker"); !os.IsNotExist(err) {
		t.Fatalf("unexpected side effect: %v", err)
	}
	if err := Run(context.Background(), dir, "", []string{"./missing"}, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("start error = %v", err)
	}
}

func TestMissingCgroupPreventsExecution(t *testing.T) {
	dir := t.TempDir()
	err := Run(context.Background(), dir, dir+"/missing", []string{"/bin/sh", "-c", "echo started >marker"}, nil)
	if err == nil {
		t.Fatal("expected a cgroup error")
	}
	if _, err := os.Stat(dir + "/marker"); !os.IsNotExist(err) {
		t.Fatalf("unexpected side effect: %v", err)
	}
}

func TestDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := Run(ctx, "", "", []string{"sleep", "12"}, nil); err != context.DeadlineExceeded {
		t.Fatalf("deadline = %v", err)
	}
}

type cancelOnReady struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnReady) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("ready")) {
		w.cancel()
	}
	return w.Buffer.Write(p)
}

func TestGracefulStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	log := &cancelOnReady{cancel: cancel}
	script := `trap 'echo stopping; exit 0' TERM; echo ready; while :; do sleep 1; done`
	err := Run(ctx, "", "", []string{"/bin/sh", "-c", script}, slog.New(slog.NewTextHandler(log, nil)))
	if err != context.Canceled || !strings.Contains(log.String(), "stopping") {
		t.Fatalf("stop = %v, output %q", err, log)
	}
}

func TestProcessGroup(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		want         error
	}{
		{"background", `sleep 12 >/dev/null 2>&1 & echo $! >pid`, nil},
		{"inherited pipes", `sleep 12 & echo $! >pid`, nil},
		{"leader exits on TERM", `sleep 12 & echo $! >pid; trap 'exit 0' TERM; echo ready; wait`, context.Canceled},
		{"leader ignores TERM", `sleep 12 & echo $! >pid; echo ready; wait`, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			log := &cancelOnReady{cancel: cancel}
			argv := []string{"/bin/sh", "-c", "trap '' TERM; " + tc.script}
			err := Run(ctx, dir, "", argv, slog.New(slog.NewTextHandler(log, nil)))
			if err != tc.want {
				t.Fatalf("run = %v, want %v, output %q", err, tc.want, log)
			}
			data, err := os.ReadFile(dir + "/pid")
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatal(err)
			}
			waitGone(t, pid)
		})
	}
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return
		}
		if runtime.GOOS == "linux" {
			// A container's PID 1 may not reap orphaned children promptly.
			stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			if bytes.Contains(stat, []byte(") Z ")) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("descendant %d is still running", pid)
}
