# Telemetry

Pluto runs without telemetry by default. Add a `telemetry` block to receive observations from local plugins and export metrics and logs over [OTLP/HTTP](https://opentelemetry.io/docs/specs/otlp/). The plugin port and the Unix control socket serve separate purposes.

```text
Command plugins ── JSON over loopback ──> Pluto ── OTLP/HTTP ──> Receiver
```

## Configure the receiver

Replace `./collect` with the path to your executable. Start an OTLP/HTTP receiver on port 4318 or set `endpoint` to an existing receiver.

```yaml
telemetry:
  listen: "127.0.0.1:0"
  endpoint: "http://127.0.0.1:4318"
  protocol: http/protobuf
  resource:
    service.name: pluto
    host.name: example-host
plugins:
  - name: sample
    command: ["./collect"]
    jobs:
      - type: cron
        intervals: [15]
```

| Field | Behavior |
| --- | --- |
| `endpoint` | Required HTTP or HTTPS base URL. Pluto appends `/v1/metrics` or `/v1/logs` after any path prefix. Omit credentials, query strings and fragments. |
| `listen` | Loopback IP and port. The default `127.0.0.1:0` asks the OS for an available port. Use a fixed loopback port if needed. |
| `protocol` | `http/protobuf` by default. Use `http/json` for OTLP JSON. |
| `resource` | String attributes shared across exports. The default `service.name` is `pluto`. Pluto sets `pluto.plugin` from the authenticated plugin name. Choose a unique `host.name` for each host to keep series separate. Pluto does not discover host identity. |
| `authorizationFile` | Optional path relative to the YAML file. At startup Pluto reads one complete Authorization header value, such as `Bearer <token>`, from a regular file of at most 8 KiB. Requires HTTPS or a literal loopback IP destination. Restart after rotation. |

Use HTTPS for remote receivers. Pluto connects directly, ignores proxy environment variables and refuses redirects. Only Pluto needs the upstream header. Keep its file private. Commands run under the agent account and can read files available to that account.

## Submit observations from a command

With telemetry enabled, Pluto sets two environment variables for each child process. Send an HTTP POST to `PLUTO_INGEST_URL` (including `/v1/collect`) with `Content-Type: application/json` and `Authorization: Bearer <PLUTO_INGEST_TOKEN>`. The token is scoped to one plugin and renewed on agent startup. Keep it out of logs and command arguments.

Submit one nonempty array per request. The local JSON format is specific to Pluto. Only the configured upstream receiver needs to understand OTLP. For example, submit this metric batch.

```json
{
  "metrics": [
    {"name": "demo.queue.depth", "value": 7, "unit": "{item}"},
    {"name": "demo.items.processed", "kind": "counter", "value": 92, "attributes": {"queue": "default"}}
  ]
}
```

Send logs in a separate request. Pluto only exports explicitly submitted records. Command stdout and stderr stay in the agent's local logs.

```json
{"logs": [{"body": "Queue sampled", "severity": "INFO", "attributes": {"queue": "default"}}]}
```

- A metric requires `name` and a finite numeric `value`. Start names with an ASCII letter and use up to 255 letters, digits, underscores, dots, hyphens or slashes. Integer values must fit a signed 64-bit integer. Decimal values use double precision.
- `kind` defaults to `gauge`. Use `counter` for a nonnegative cumulative monotonic total and supply `startTimeUnixNano` when known. Keep `unit` and `kind` consistent for a metric name.
- A log requires a nonempty `body`. Severity defaults to `INFO`. Pluto accepts `TRACE`, `DEBUG`, `INFO`, `WARN`, `ERROR` and `FATAL`.
- Both signals accept `timeUnixNano` as an integer Unix timestamp in nanoseconds. Omit it to use receipt time. A record or resource can have up to 128 string attributes, including those added by Pluto.

## Delivery and failures

Pluto accepts up to eight batches in flight. Each request can carry at most 1 MiB and 8,192 records. Split larger submissions into separate requests.

| Local HTTP status | Meaning |
| --- | --- |
| 204 | The upstream receiver accepted the batch. |
| 400, 401, 413, 415 | Invalid batch, invalid token, oversized request or wrong content type. |
| 429 | All eight slots are busy. |
| 502 | Export failed or the receiver rejected records. Check the agent's stderr. |

Wait for the response before exiting and return a nonzero exit code on failure. Allow more than ten seconds per submission in the job timeout. Pluto makes up to three attempts within ten seconds for transport failures and HTTP 408, 429, 502, 503 or 504. Partial rejection ends the request without a retry. Connection failures after acceptance can cause duplicates.

There is no durable queue. Stopping the agent cancels outstanding requests. The next scheduled run samples fresh data. This version supports metrics and logs over HTTP. It does not implement traces or gRPC.
