package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/linrl3/pluto"
)

// Store manual enable/disable choices separately from the user's YAML. A
// different configuration on the same socket must not inherit old overrides.
type switches struct {
	ConfigID string          `json:"configID"`
	Enabled  map[string]bool `json:"enabled"`
}

type agent struct {
	*pluto.Manager
	mu     sync.Mutex
	closed bool
	path   string
	state  switches
}

func newAgent(cfg pluto.Config, path string, logger *slog.Logger) (*agent, error) {
	a := &agent{path: path}
	if path != "" {
		b, err := json.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		a.state = switches{fmt.Sprintf("%x", sha256.Sum256(b)), make(map[string]bool)}
		data, err := os.ReadFile(path)
		if err == nil {
			var saved switches
			if err := json.Unmarshal(data, &saved); err != nil || saved.ConfigID == "" || saved.Enabled == nil {
				return nil, fmt.Errorf("invalid switch state %s", path)
			}
			if saved.ConfigID == a.state.ConfigID {
				a.state = saved
				cfg.Plugins = slices.Clone(cfg.Plugins)
				for i, p := range cfg.Plugins {
					if v, ok := saved.Enabled[p.Name]; ok {
						cfg.Plugins[i].Enable = &v
					}
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	m, err := pluto.New(cfg, logger)
	if err != nil {
		return nil, err
	}
	a.Manager = m
	return a, nil
}

func (a *agent) Start(name string) error { return a.change(name, true) }
func (a *agent) Stop(name string) error  { return a.change(name, false) }

func (a *agent) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	a.Manager.Close()
}

func (a *agent) change(name string, enable bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return errors.New("agent is shutting down")
	}
	if _, err := a.Status(name); err != nil {
		return err
	}
	if a.path != "" {
		next := switches{a.state.ConfigID, maps.Clone(a.state.Enabled)}
		next.Enabled[name] = enable
		if err := next.save(a.path); err != nil {
			return err
		}
		a.state = next
	}
	if enable {
		return a.Manager.Start(name)
	}
	return a.Manager.Stop(name)
}

func (s switches) save(path string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".switches-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(s)
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
