package pluto

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.yml")
	const document = `plugins:
  - name: example
    command: [./run, "fixed arg"]
    dir: worker
    jobs:
      - type: startup
        args: ["", "two words"]
      - type: cron
        intervals: [604800]
      - type: random
        intervals: [1, 1]
      - type: schedule
        plans: ["09:15", "*:45", "23:*"]
`
	load := func(data string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	cfg, err := load(document)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Plugins[0]
	if len(p.Jobs) != 4 || p.Dir != filepath.Join(dir, "worker") || p.Jobs[0].Args[1] != "two words" {
		t.Fatalf("unexpected config: %#v", p)
	}
	_, err = load(strings.Replace(document, "604800", "privatevalue", 1))
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("invalid interval error should omit the value: %v", err)
	}
	for _, s := range []string{
		"", "plugins: []", "plugins: [null]", "plugins: [{",
		document + "---\nplugins: []",
		strings.Replace(document, "command:", "cmd:", 1),
		strings.Replace(document, "dir: worker", "dir: worker\n    dir: other", 1),
		strings.Replace(document, "dir: worker", "enable: null", 1),
		strings.Replace(document, "  - name:", "  - null\n  - name:", 1),
		strings.Replace(document, "jobs:", "jobs:\n      - null", 1),
		strings.Replace(document, "./run", "null", 1),
		strings.Replace(document, "args:", "arg:", 1),
		strings.Replace(document, "604800", "1.9", 1),
		strings.Replace(document, "type: startup", "type: startup\n        timeoutSec: 0.5", 1),
	} {
		if _, err := load(s); err == nil {
			t.Errorf("accepted invalid document %q", s)
		}
	}
}

func TestValidatePlugins(t *testing.T) {
	valid := Plugin{Name: "demo", Command: []string{"echo"}, Jobs: []Job{{Type: "startup"}}}
	for _, plugins := range [][]Plugin{
		nil, {valid, valid}, {{Name: ""}}, {{Name: "../x", Command: valid.Command, Jobs: valid.Jobs}},
		{{Name: "demo", Command: valid.Command}}, {{Name: "demo", Jobs: valid.Jobs}},
		{{Name: "demo", Command: []string{"echo", "\x00"}, Jobs: valid.Jobs}},
		{{Name: "demo", Command: valid.Command, Jobs: valid.Jobs, Cgroup: "relative"}},
	} {
		if _, err := New(Config{Plugins: plugins}, nil); err == nil {
			t.Errorf("accepted invalid plugins %#v", plugins)
		}
	}
}

func TestInvalidJobs(t *testing.T) {
	for _, j := range []Job{
		{}, {Type: "unknown"}, {Type: "startup", Args: []string{"\x00"}},
		{Type: "cron"}, {Type: "cron", Intervals: []int{0}}, {Type: "cron", Intervals: []int{maxSeconds + 1}},
		{Type: "cron", Intervals: []int{1, 2}}, {Type: "random", Intervals: []int{3}},
		{Type: "random", Intervals: []int{9, 2}}, {Type: "random", Intervals: []int{0, 3}},
		{Type: "random", Intervals: []int{3, maxSeconds + 1}},
		{Type: "schedule"}, {Type: "schedule", Plans: []string{"*:30", "24:00"}},
		{Type: "startup", Intervals: []int{3}}, {Type: "startup", Plans: []string{"*:*"}},
		{Type: "startup", TimeoutSec: -1}, {Type: "startup", RestartMode: "sometimes"},
		{Type: "startup", RestartMode: "always", RestartIntervalSec: -1},
		{Type: "startup", RestartIntervalSec: 3}, {Type: "cron", Intervals: []int{2}, RestartMode: "always"},
	} {
		if err := j.validate(); err == nil {
			t.Errorf("accepted invalid job %#v", j)
		}
	}
}

func TestTelemetryConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const good = `telemetry:
  endpoint: https://collector.example.org:4318
  authorizationFile: ./auth
  resource:
    service.name: sample
plugins:
  - name: example
    command: [./collect]
    jobs:
      - type: cron
        intervals: [30]
`
	load := func(data string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	cfg, err := load(good)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Plugins[0].Dir != filepath.Dir(path) || cfg.Telemetry.AuthorizationFile != filepath.Join(filepath.Dir(path), "auth") {
		t.Fatal("incorrect path resolution")
	}
	for _, bad := range []string{
		strings.Replace(good, "https://collector.example.org:4318", "missing-scheme", 1),
		strings.Replace(good, "authorizationFile", "credentials", 1),
		strings.Replace(good, "endpoint:", "listen: 0.0.0.0:1999\n  endpoint:", 1),
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("accepted invalid config %q", bad)
		}
	}
	if m, err := New(cfg, nil); err == nil {
		m.Close()
		t.Fatal("started with missing authorization file")
	}
}
