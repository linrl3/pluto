// Package pluto schedules and supervises local commands. A plugin groups jobs
// that share a command and can be started or stopped together.
package pluto

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/linrl3/pluto/internal/telemetry"
	"go.yaml.in/yaml/v3"
)

// Config is the complete configuration for one manager.
type Config struct {
	Plugins   []Plugin         `yaml:"plugins"`
	Telemetry *TelemetryConfig `yaml:"telemetry,omitempty" json:",omitempty"`
}

// TelemetryConfig enables the local receiver and OTLP exporter.
type TelemetryConfig = telemetry.Config

// Plugin runs Command followed by each job's Args. Nil switches default to true.
type Plugin struct {
	Name      string   `yaml:"name"`
	Command   []string `yaml:"command"`
	Dir       string   `yaml:"dir,omitempty"`
	Cgroup    string   `yaml:"cgroup,omitempty"`
	Enable    *bool    `yaml:"enable,omitempty"`
	AutoStart *bool    `yaml:"autoStart,omitempty"`
	Jobs      []Job    `yaml:"jobs"`
}

// Job selects one schedule. All interval and timeout values are in seconds.
type Job struct {
	Type               string   `yaml:"type"`
	Args               []string `yaml:"args,omitempty"`
	Intervals          []int    `yaml:"intervals,omitempty"`
	Plans              []string `yaml:"plans,omitempty"`
	RestartMode        string   `yaml:"restartMode,omitempty"`
	RestartIntervalSec int      `yaml:"restartIntervalSec,omitempty"`
	TimeoutSec         int      `yaml:"timeoutSec,omitempty"`
}

// Load reads one YAML document. Relative plugin and authorization paths resolve
// against the configuration file, so invoking the CLI elsewhere is safe.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	// The typed decoder drops null slice elements, treats null switches as
	// omitted and truncates floating-point durations to whole seconds.
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Config{}, fmt.Errorf("decode %s: %w", path, err)
	}
	if err := checkScalars(&doc); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	var cfg Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		// Type errors can include the beginning of an argument value.
		var mismatch *yaml.TypeError
		if errors.As(err, &mismatch) {
			for _, msg := range mismatch.Errors {
				if line, _, ok := strings.Cut(msg, ": cannot unmarshal "); ok {
					return Config{}, fmt.Errorf("%s: %s: unexpected YAML value type", path, line)
				}
			}
		}
		return Config{}, fmt.Errorf("decode %s: %w", path, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Config{}, fmt.Errorf("%s: expected exactly one YAML document", path)
	}
	base, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Config{}, err
	}
	for i := range cfg.Plugins {
		p := &cfg.Plugins[i]
		if !filepath.IsAbs(p.Dir) {
			p.Dir = filepath.Join(base, p.Dir)
		}
	}
	if t := cfg.Telemetry; t != nil && t.AuthorizationFile != "" && !filepath.IsAbs(t.AuthorizationFile) {
		t.AuthorizationFile = filepath.Join(base, t.AuthorizationFile)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func checkScalars(n *yaml.Node) error {
	switch n.ShortTag() {
	case "!!null":
		return fmt.Errorf("line %d: null is not allowed", n.Line)
	case "!!float":
		return fmt.Errorf("line %d: use whole seconds or quote decimal arguments", n.Line)
	}
	for _, child := range n.Content {
		if err := checkScalars(child); err != nil {
			return err
		}
	}
	return nil
}

var pluginName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

// Validate checks all jobs, including disabled ones, without executing commands.
func (cfg Config) Validate() error {
	if len(cfg.Plugins) == 0 {
		return errors.New("plugins must contain at least one entry")
	}
	if cfg.Telemetry != nil {
		if err := cfg.Telemetry.Validate(); err != nil {
			return fmt.Errorf("telemetry: %w", err)
		}
	}
	names := make(map[string]bool)
	for i, p := range cfg.Plugins {
		if !pluginName.MatchString(p.Name) {
			return fmt.Errorf("plugins[%d]: invalid or missing name", i)
		}
		if names[p.Name] {
			return fmt.Errorf("duplicate plugin %q", p.Name)
		}
		names[p.Name] = true
		if len(p.Command) == 0 || strings.TrimSpace(p.Command[0]) == "" || hasNUL(p.Command) {
			return fmt.Errorf("%s: invalid or missing command", p.Name)
		}
		if strings.ContainsRune(p.Dir, 0) {
			return fmt.Errorf("%s: invalid working directory", p.Name)
		}
		if p.Cgroup != "" && (runtime.GOOS != "linux" || !filepath.IsAbs(p.Cgroup) || strings.ContainsRune(p.Cgroup, 0)) {
			return fmt.Errorf("%s: cgroup requires an absolute path on Linux", p.Name)
		}
		if len(p.Jobs) == 0 {
			return fmt.Errorf("%s: jobs must contain at least one entry", p.Name)
		}
		for k, job := range p.Jobs {
			if err := job.validate(); err != nil {
				return fmt.Errorf("%s job %d: %w", p.Name, k+1, err)
			}
		}
	}
	return nil
}

func hasNUL(args []string) bool {
	for _, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return true
		}
	}
	return false
}

const maxSeconds = 7 * 24 * 60 * 60

func (j Job) validate() error {
	if hasNUL(j.Args) {
		return errors.New("invalid argument")
	}
	if j.TimeoutSec < 0 || j.TimeoutSec > maxSeconds {
		return fmt.Errorf("timeoutSec must be between 0 and %d", maxSeconds)
	}
	if j.Type != "startup" && (j.RestartMode != "" || j.RestartIntervalSec != 0) {
		return errors.New("only startup accepts restart options")
	}
	if j.Type != "schedule" && len(j.Plans) != 0 {
		return errors.New("only schedule accepts plans")
	}
	if j.Type != "cron" && j.Type != "random" && len(j.Intervals) != 0 {
		return errors.New("only cron and random accept intervals")
	}
	switch j.Type {
	case "startup":
		switch j.RestartMode {
		case "":
			if j.RestartIntervalSec != 0 {
				return errors.New("restartIntervalSec requires restartMode")
			}
		case "always", "on-success", "on-failure":
		default:
			return errors.New("invalid restartMode")
		}
		if j.RestartIntervalSec < 0 || j.RestartIntervalSec > maxSeconds {
			return fmt.Errorf("restartIntervalSec must be between 0 and %d", maxSeconds)
		}
	case "cron":
		if len(j.Intervals) != 1 || j.Intervals[0] < 1 || j.Intervals[0] > maxSeconds {
			return fmt.Errorf("cron needs one interval in [1, %d]", maxSeconds)
		}
	case "random":
		v := j.Intervals
		if len(v) != 2 || v[0] < 1 || v[1] < v[0] || v[1] > maxSeconds {
			return fmt.Errorf("random needs [min, max] with 1 <= min <= max <= %d", maxSeconds)
		}
	case "schedule":
		if len(j.Plans) == 0 {
			return errors.New("schedule needs at least one plan")
		}
		for _, s := range j.Plans {
			if _, err := parsePlan(s); err != nil {
				return err
			}
		}
	default:
		return errors.New("type must be startup, cron, random or schedule")
	}
	return nil
}
