# Configuration and operations

Pluto reads one YAML document at startup. `pluto check -c FILE` validates its structure and scheduling rules without starting anything. It does not check script existence, executable permissions, resource delegation, credential files or receiver availability. Check the runtime logs and `listjob` for launch failures.

## Plugin fields

The top-level `plugins` list must contain at least one group. The optional top-level [`telemetry` block](telemetry.md) enables local submission and OTLP export. Unknown fields, duplicate names, null values and invalid jobs fail validation, even in disabled groups. Quote time patterns and arguments that could be interpreted as YAML numbers or booleans.

| Field | Meaning |
| --- | --- |
| `name` | Required unique identifier, 1–128 ASCII characters. Begin with a letter or digit. The remaining characters can also include dot, underscore and hyphen. |
| `command` | Required argument vector, beginning with the executable. For example, `["/bin/sh", "./sample.sh"]`. |
| `dir` | Working directory. An omitted or relative path in YAML uses the configuration file's directory as its base. A programmatic `Config` uses the host process's working directory as its base. |
| `enable` | Defaults to true. A disabled group can be explicitly started. |
| `autoStart` | Defaults to true. Set false for manual startup, even when enabled. |
| `jobs` | Required nonempty list. The array position starting at 1 identifies each job in status and logs. |
| `cgroup` | Optional absolute path to a prepared Linux cgroup v2 directory. See resource controls below. |

The process receives `command` followed by the job's optional `args` array. Each element is one argument, including spaces or empty strings. A bare executable name is resolved through PATH. Use `./program` for a local binary. Pluto performs no shell expansion, interpolation, globbing, piping or redirection. A shell runs only when explicitly selected as the executable or by the script's own interpreter line.

## Timing

Use whole seconds for all durations.

| Field | Range | Default |
| --- | --- | --- |
| `intervals` | 1–604800 per entry | Required for `cron` and `random` |
| `timeoutSec` | 0–604800 | Omit or set to 0 for unlimited runtime |
| `restartIntervalSec` | 0–604800 | Omit or set to 0 for a 30-second restart delay |

The timeout applies to each attempt. A timeout counts as a failure. Process cleanup can extend beyond the timeout.

```yaml
plugins:
  - name: example
    command: ["/bin/echo"]
    jobs:
      - type: startup
        args: ["run now"]
        restartMode: on-failure
        restartIntervalSec: 15
      - type: cron
        intervals: [60]
        args: ["fixed interval"]
      - type: random
        intervals: [120, 180]
        args: ["jittered"]
      - type: schedule
        plans: ["09:00", "*:15", "17:*"]
        args: ["local time"]
```

- **startup** runs immediately. The default is one attempt. `always`, `on-success` and `on-failure` apply to the latest outcome. Success requires exit code zero. Launch errors, signals and timeouts count as failures. The restart delay begins when the attempt finishes. Set `restartIntervalSec` only with a restart mode.
- **cron** accepts exactly one interval. It keeps a fixed cadence from activation and skips ticks while the previous run is active. Specify the interval in seconds.
- **random** waits before the first run and after each completion. Both interval bounds are inclusive and equal values are valid.
- **schedule** accepts one or more local `HH:MM` patterns. Hours range from 0 to 23 and minutes from 0 to 59. Either field may be `*`. Matching plans coalesce into one run per minute. The trigger window includes seconds 0–3. After a backward clock correction, the job waits until the Unix minute advances past its last trigger. During a daylight-saving transition, repeated local times in distinct Unix minutes can run twice.

One worker serializes each job. Different jobs can run concurrently, even within one plugin. Activation follows configuration order without readiness guarantees. Missed runs are skipped. There is no run queue or downtime replay.

## Local control

Run the server and client commands as the same user. The default socket is `$HOME/.pluto/pluto.sock`. Pass the same `--socket PATH` to the server and client commands for a different instance. The final parent directory must be private, owned by the current user and free of group or world permissions. Pluto creates a missing directory with mode 0700 and sets the socket to 0600. Keep the full path short enough for the operating system.

| Command | HTTP request on the Unix socket |
| --- | --- |
| `ping` | `GET /ping` |
| `version` | `GET /version` |
| `list [-p NAME]` | `GET /plugin/list` |
| `listjob [-p NAME]` | `GET /plugin/listjob` |
| `start -p NAME` | `POST /plugin/start?plugin=NAME` |
| `stop -p NAME` | `POST /plugin/stop?plugin=NAME` |

The two list routes accept an optional `plugin` query parameter and return JSON arrays. Use `--json` with the corresponding CLI command for the raw response. `pluto --version` prints the local binary version offline. A start acknowledges scheduling, so the command can succeed before the first process starts. Repeating start on an active group has no effect. A finished group can be started again.

- A group is `running` while any job is active, including a job waiting for its next trigger. After all jobs finish naturally, the group is `completed` or `failed`.
- A job is `waiting`, `running`, `completed`, `failed`, `stopped` or `disabled`. `lastResult` reflects the most recent finished attempt. Status never includes argument lists.
- Manual changes are recorded in `<socket>.state.json` with mode 0600 via a temporary file and rename. Only switches for a matching configuration fingerprint apply. An explicit start enables the group, while `autoStart: false` continues to require manual activation on each boot. A failed save rejects the change. `--ephemeral` ignores saved switches and leaves them untouched.
- To change the job definitions, validate the new file, stop the agent and restart it. To discard overrides, move the state file aside with the agent stopped. A stale socket blocks startup. Verify that the old agent and its tasks are gone before removing that socket.

## Processes and resources

The agent runs in the foreground. SIGINT, SIGTERM, SIGQUIT and SIGHUP trigger shutdown. Stop cancels waits, sends SIGTERM to each active process group and escalates to SIGKILL after up to two seconds. Remaining background workers in that group are also cleaned up after the leader exits. Use foreground commands that keep their children in the group. Pluto does not discover processes left by a previous hard crash.

By default there are no CPU or memory caps beyond those of the host environment. To apply a per-plugin limit on Linux, provision a cgroup v2 directory externally, set its quotas there and point `cgroup` to it. The kernel and runtime policy must allow `clone3` with `CLONE_INTO_CGROUP`. A failure prevents that attempt from running outside the group. Pluto never creates, resets or sweeps a host cgroup hierarchy. macOS rejects the option.

The server writes both job streams and its own events to stderr as JSON lines. Filter by `plugin`, `job`, `type` and `stream`. Output lines larger than 16 KiB are split into chunks. Supply a continuously draining log destination and configure rotation externally. An embedded host can pass its own `*slog.Logger` to `pluto.New`.
