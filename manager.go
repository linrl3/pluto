package pluto

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"sync"
	"time"

	"github.com/linrl3/pluto/internal/runner"
	"github.com/linrl3/pluto/internal/telemetry"
)

// Manager owns the lifetime of a set of plugins. Its methods are safe for
// concurrent use. Use New to create one and Close to release its processes.
type Manager struct {
	mu       sync.Mutex // serialize lifecycle changes, never needed by jobs
	closed   bool
	groups   []*group
	byName   map[string]*group
	receiver *telemetry.Server
}

type group struct {
	plugin Plugin
	env    []string
	logger *slog.Logger
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu    sync.Mutex // protects state while jobs publish progress
	state PluginStatus
}

// New validates and snapshots the configuration and opens the optional
// loopback receiver. No jobs start until StartAll or Start is called.
// A nil logger uses the standard slog logger.
func New(cfg Config, logger *slog.Logger) (*Manager, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	m := &Manager{byName: make(map[string]*group)}
	for _, p := range cfg.Plugins {
		p.Command = slices.Clone(p.Command)
		p.Enable, p.AutoStart = clone(p.Enable), clone(p.AutoStart)
		p.Jobs = slices.Clone(p.Jobs)
		s := PluginStatus{Name: p.Name, Status: "stopped"}
		if p.Enable != nil && !*p.Enable {
			s.Status = "disabled"
		}
		for i, job := range p.Jobs {
			p.Jobs[i].Args = slices.Clone(job.Args)
			p.Jobs[i].Plans = slices.Clone(job.Plans)
			p.Jobs[i].Intervals = slices.Clone(job.Intervals)
			s.Jobs = append(s.Jobs, JobStatus{Index: i + 1, Type: job.Type, Status: s.Status})
		}
		g := &group{plugin: p, logger: logger.With("plugin", p.Name), state: s}
		m.groups = append(m.groups, g)
		m.byName[p.Name] = g
	}
	if cfg.Telemetry != nil {
		names := slices.Collect(maps.Keys(m.byName))
		receiver, err := telemetry.NewServer(*cfg.Telemetry, names, logger)
		if err != nil {
			return nil, fmt.Errorf("telemetry: %w", err)
		}
		m.receiver = receiver
		for _, g := range m.groups {
			g.env = receiver.Env(g.plugin.Name)
		}
	}
	return m, nil
}

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

var errClosed = errors.New("manager is closed")

// StartAll schedules enabled, auto-start plugins in declaration order.
func (m *Manager) StartAll() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errClosed
	}
	for _, g := range m.groups {
		p := g.plugin
		if (p.Enable == nil || *p.Enable) && (p.AutoStart == nil || *p.AutoStart) {
			g.start()
		}
	}
	return nil
}

// Start schedules one plugin, even if initially disabled. Already active
// plugins are left alone. A completed one-shot can be started again.
func (m *Manager) Start(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errClosed
	}
	g, ok := m.byName[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	g.start()
	return nil
}

// Stop cancels all jobs in a plugin and waits for its processes to exit.
func (m *Manager) Stop(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errClosed
	}
	g, ok := m.byName[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	g.stop()
	return nil
}

// Close cancels all plugins together before waiting for their workers.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for _, g := range m.groups {
		if g.cancel != nil {
			g.cancel()
		}
	}
	for _, g := range m.groups {
		g.stop()
	}
	if m.receiver != nil {
		m.receiver.Close()
	}
}

// Status returns independent snapshots. An empty name selects all plugins.
func (m *Manager) Status(name string) ([]PluginStatus, error) {
	if name != "" {
		g, ok := m.byName[name]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return []PluginStatus{g.snapshot()}, nil
	}
	rows := make([]PluginStatus, 0, len(m.groups))
	for _, g := range m.groups {
		rows = append(rows, g.snapshot())
	}
	return rows, nil
}

func (g *group) snapshot() PluginStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.state
	s.LastStart = clone(s.LastStart)
	s.Jobs = slices.Clone(s.Jobs)
	for i := range s.Jobs {
		s.Jobs[i].LastStart = clone(s.Jobs[i].LastStart)
	}
	return s
}

func (g *group) start() {
	g.mu.Lock()
	if g.state.Status == "running" {
		g.mu.Unlock()
		return
	}
	now := time.Now()
	g.state.Status, g.state.LastStart = "running", &now
	for i := range g.state.Jobs {
		g.state.Jobs[i].Status = "waiting"
	}
	g.mu.Unlock()

	if g.cancel != nil {
		g.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.cancel = cancel
	g.wg.Add(len(g.plugin.Jobs))
	for i := range g.plugin.Jobs {
		go g.worker(ctx, i)
	}
}

func (g *group) stop() {
	if g.cancel != nil {
		g.cancel()
		g.wg.Wait()
		g.cancel = nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state.Status = "stopped"
	for i := range g.state.Jobs {
		g.state.Jobs[i].Status = "stopped"
	}
}

func (g *group) worker(ctx context.Context, i int) {
	defer g.wg.Done()
	job := g.plugin.Jobs[i]
	logger := g.logger.With("job", i+1, "type", job.Type)
	argv := slices.Concat(g.plugin.Command, job.Args)
	var lastErr error
	job.loop(ctx, func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		now := time.Now()
		g.mu.Lock()
		g.state.Jobs[i].Status, g.state.Jobs[i].LastStart = "running", &now
		g.mu.Unlock()

		attempt := ctx
		if job.TimeoutSec > 0 {
			var cancel context.CancelFunc
			attempt, cancel = context.WithTimeout(ctx, time.Duration(job.TimeoutSec)*time.Second)
			defer cancel()
		}
		logger.Info("starting")
		lastErr = runner.Run(attempt, g.plugin.Dir, g.plugin.Cgroup, argv, logger, g.env...)
		result := outcome(lastErr)
		if lastErr != nil && ctx.Err() == nil {
			logger.Error("job failed", "result", result, "error", lastErr)
		} else {
			logger.Info("finished", "result", result)
		}
		g.mu.Lock()
		g.state.Jobs[i].Status, g.state.Jobs[i].LastResult = "waiting", result
		g.mu.Unlock()
		return lastErr
	})

	g.mu.Lock()
	defer g.mu.Unlock()
	if ctx.Err() != nil {
		g.state.Jobs[i].Status = "stopped"
		return
	}
	g.state.Jobs[i].Status = "completed"
	if lastErr != nil {
		g.state.Jobs[i].Status = "failed"
	}
	final := "completed"
	for _, s := range g.state.Jobs {
		switch s.Status {
		case "running", "waiting":
			return
		case "failed":
			final = "failed"
		}
	}
	g.state.Status = final
}

func outcome(err error) string {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "success"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &exit):
		return exit.Error()
	default:
		return "execution error"
	}
}
