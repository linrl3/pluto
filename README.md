# Pluto

Pluto schedules local scripts and supervises foreground processes on Linux and macOS. One binary handles both roles. Run `pluto server` to host the jobs, then use `pluto listjob`, `pluto start` and `pluto stop` to manage them through a private Unix socket.

Bring your own scripts or executables. They can submit metrics and logs to Pluto for [OpenTelemetry export](docs/telemetry.md). Pluto reads a YAML file, runs commands as the current user and writes structured logs to stderr. You can also [embed the scheduler in Go](#embed-in-go).

## Quick start

You'll need Go 1.23 or newer. From the repository root, build Pluto and run the [clock example](examples/pluto.yaml).

```sh
go build -trimpath -buildvcs=false -o bin/pluto ./cmd/pluto
./bin/pluto check -c examples/pluto.yaml
./bin/pluto server -c examples/pluto.yaml --ephemeral
```

The server stays in the foreground. It runs `/bin/date` once at startup and every ten seconds afterward. Open a second terminal in the same directory.

```sh
./bin/pluto ping
./bin/pluto list
./bin/pluto listjob -p clock
./bin/pluto stop -p clock
./bin/pluto start -p clock
./bin/pluto listjob --json
```

Expect `pong!` from `ping`. In `listjob`, the startup job shows `completed` after it exits. The periodic job shows `waiting` between runs. Press Ctrl+C in the first terminal to stop the server and its jobs.

The example uses `--ephemeral` so manual changes last only for this session. By default, Pluto saves enable and disable choices next to the socket and restores them when the same configuration is loaded.

## Schedule a script

A plugin is a group of jobs that share a command and can be started or stopped together. For example, save this as `pluto.yaml` beside your own `collect.py` to run the script every minute with a 45-second timeout.

```yaml
plugins:
  - name: sample
    command: ["python3", "./collect.py"]
    jobs:
      - type: cron
        intervals: [60]
        timeoutSec: 45
        args: ["--format", "json"]
```

Run `./bin/pluto check` and then `./bin/pluto server` from the directory containing `pluto.yaml`. Pluto appends each item in `args` to `command` as a separate argument. The default working directory is the directory containing the configuration file.

| Job type | When it runs |
| --- | --- |
| `startup` | Immediately, once or with a restart policy |
| `cron` | At fixed intervals in seconds, starting after the first interval |
| `random` | After a random delay between two inclusive bounds |
| `schedule` | At matching local clock minutes, such as `"09:30"` or `"*:15"` |

A job runs one attempt at a time and skips missed triggers. Different jobs can run concurrently. Use foreground commands and trusted configurations. Child processes inherit the agent's permissions and environment.

See the [configuration and operations guide](docs/configuration.md) for restart policies, timeouts, saved state, local HTTP endpoints and optional Linux cgroup v2 support. Review the [security model](SECURITY.md) before deployment.

## Export metrics and logs

Add a top-level `telemetry` block to your configuration when a script needs to report observations.

```yaml
telemetry:
  endpoint: "http://127.0.0.1:4318"
```

Pluto gives each plugin a local URL and a token. Scripts submit JSON over loopback. Pluto validates the batch, adds resource attributes and sends it to an OTLP/HTTP receiver. Omit `telemetry` to run jobs without the telemetry listener or exporter. See [the submission format and examples](docs/telemetry.md).

## Embed in Go

Import `github.com/linrl3/pluto` to manage jobs from a Go application. The host controls the lifecycle. The library skips the CLI control socket and saved state. With `telemetry` configured, `New` opens the loopback receiver and `Close` releases it.

```go
import (
    "context"

    "github.com/linrl3/pluto"
)

func supervise(ctx context.Context, path string) error {
    cfg, err := pluto.Load(path)
    if err != nil {
        return err
    }
    manager, err := pluto.New(cfg, nil)
    if err != nil {
        return err
    }
    defer manager.Close()
    if err := manager.StartAll(); err != nil {
        return err
    }
    <-ctx.Done()
    return nil
}
```

Use `Start(name)`, `Stop(name)` and `Status(name)` to control individual plugins. `Status("")` returns all plugins. Scheduling is asynchronous. Check job status or logs for the outcome of each attempt.

## Development

Run `make verify` to check formatting and dependencies, run Go vet and race-enabled tests, and validate the example. See [Contributing](CONTRIBUTING.md) for prerequisites and the project layout.

## License

Pluto is available under the [MIT + NO CLAUDE License, version 1.0](LICENSE) (`LicenseRef-MITNC-1.0`). This is a source-available license. Section 2 excludes Anthropic and related parties from the grant. Section 2(c) allows independent users to choose their own tools for their own non-Anthropic purposes.

Third-party components retain their own licenses. See [third-party notices](THIRD_PARTY_NOTICES.md) for details.
