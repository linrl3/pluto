package pluto

import (
	"errors"
	"time"
)

// ErrNotFound indicates an unknown plugin name.
var ErrNotFound = errors.New("plugin not found")

// PluginStatus is a snapshot of one group of jobs, in configuration order.
type PluginStatus struct {
	Name      string      `json:"name"`
	Status    string      `json:"status"`
	LastStart *time.Time  `json:"lastStart,omitempty"`
	Jobs      []JobStatus `json:"jobs,omitempty"`
}

// JobStatus identifies a job by its one-based position within a plugin.
// LastResult reports the most recent finished attempt, including launch failures.
type JobStatus struct {
	Index      int        `json:"index"`
	Type       string     `json:"type"`
	Status     string     `json:"status"`
	LastStart  *time.Time `json:"lastStart,omitempty"`
	LastResult string     `json:"lastResult,omitempty"`
}
