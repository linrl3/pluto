// Package runner executes foreground commands and owns their process groups.
package runner

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	gracePeriod = 2 * time.Second
	lineSize    = 16 * 1024
)

// Run starts argv directly, without a shell. Cancellation takes precedence
// over any exit status produced while shutting down.
func Run(ctx context.Context, dir, cgroupPath string, argv []string, logger *slog.Logger, env ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("empty command")
	}
	if logger == nil {
		logger = slog.Default()
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Cancel = nil // Check ctx on Start; supervise the whole group ourselves.
	cmd.Dir = dir
	if len(env) != 0 {
		cmd.Env = append(cmd.Environ(), env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, out, err := os.Pipe()
	if err != nil {
		return err
	}
	defer stdout.Close()
	stderr, errOut, err := os.Pipe()
	if err != nil {
		out.Close()
		return err
	}
	defer stderr.Close()
	cmd.Stdout, cmd.Stderr = out, errOut
	cleanup, err := configureGroup(cmd, cgroupPath)
	if err == nil {
		err = cmd.Start()
		cleanup()
	}
	out.Close()
	errOut.Close()
	if err != nil {
		return err
	}

	drained := make(chan struct{}, 2)
	go stream(stdout, logger.With("stream", "stdout"), slog.LevelInfo, drained)
	go stream(stderr, logger.With("stream", "stderr"), slog.LevelWarn, drained)
	observeErr := supervise(ctx, cmd.Process.Pid, stdout, stderr, drained)
	err = cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if observeErr != nil {
		return errors.Join(observeErr, err)
	}
	return err
}

// ReadLine splits oversized lines instead of growing a buffer indefinitely
// or stopping the reader and blocking the child on a full pipe.
func stream(r io.Reader, logger *slog.Logger, level slog.Level, drained chan<- struct{}) {
	defer func() { drained <- struct{}{} }()
	reader := bufio.NewReaderSize(r, lineSize)
	continued := false
	for {
		line, more, err := reader.ReadLine()
		if err != nil {
			return
		}
		if !continued || len(line) > 0 {
			logger.Log(context.Background(), level, string(line))
		}
		continued = more
	}
}

// Observe exit without reaping the leader. Its PID must stay reserved until
// the last group signal, even if a descendant closed both output streams.
func supervise(ctx context.Context, pid int, stdout, stderr *os.File, drained <-chan struct{}) error {
	exited := make(chan error, 1)
	go func(result chan<- error) { result <- observeExit(pid) }(exited)

	var err error
	select {
	case err = <-exited:
		exited = nil
	case <-ctx.Done():
	}

	if err != syscall.ECHILD {
		syscall.Kill(-pid, syscall.SIGTERM)
	}
	timer := time.NewTimer(gracePeriod)
	defer timer.Stop()
	remaining := 2
grace:
	for err == nil && (exited != nil || remaining > 0) {
		select {
		case err = <-exited:
			exited = nil
		case <-drained:
			remaining--
		case <-timer.C:
			break grace
		}
	}

	// Sweep the group even when the leader exited normally and both pipes
	// reached EOF. Background descendants may have redirected their output.
	if err != syscall.ECHILD {
		syscall.Kill(-pid, syscall.SIGKILL)
	}
	if exited != nil {
		err = <-exited
	}
	if remaining > 0 {
		// A process outside this group may hold a duplicate write end.
		stdout.Close()
		stderr.Close()
		for range remaining {
			<-drained
		}
	}
	return err
}
