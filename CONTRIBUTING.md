# Working on Pluto

Use Go 1.23 or later on Linux or macOS. Run `make build` to build `bin/pluto` and `make verify` before submitting a change. The race detector needs a working C compiler. Go 1.25 and above also run virtual-clock tests.

- The root Go package owns validation, scheduling and plugin state. New job options need validation, an example and tests for cancellation.
- `internal/runner` owns subprocesses, group signals and output capture. Exercise both Linux and macOS when changing it.
- `internal/control` implements local HTTP requests over a Unix socket. `cmd/pluto` owns flags, signal handling and persistence.
- `internal/telemetry` handles plugin submissions, conversion and OTLP/HTTP delivery. Use loopback test servers for both signals.
- Keep examples self-contained. Use local commands and temporary directories in tests. Exclude production scripts, credentials, deployment settings and generated binaries.
- Include the failing case when fixing a bug. For timing tests, use the virtual clock or a bounded wait on an observable condition.

In your pull request, describe the behavior change, the operating systems you tested and the checks you ran. Report sensitive issues using the [security guidance](SECURITY.md).
