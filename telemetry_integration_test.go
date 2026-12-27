package pluto_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linrl3/pluto"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

// Run the test executable as an ordinary command plugin, with no OTLP client.
func TestCommandTelemetry(t *testing.T) {
	const marker = "pluto-test-plugin"
	if len(os.Args) == 4 && os.Args[2] == "--" && os.Args[3] == marker {
		token := os.Getenv("PLUTO_INGEST_TOKEN")
		if token == "" || token == "inherited" {
			t.Fatal("missing plugin token")
		}
		client := &http.Client{
			Transport: &http.Transport{}, Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		for _, body := range []string{
			`{"metrics":[{"name":"demo.items","value":42}]}`,
			`{"logs":[{"body":"done"}]}`,
		} {
			req, err := http.NewRequest(http.MethodPost, os.Getenv("PLUTO_INGEST_URL"), strings.NewReader(body))
			if err != nil {
				t.Fatal("missing plugin URL")
			}
			addr, err := netip.ParseAddr(req.URL.Hostname())
			if err != nil || !addr.IsLoopback() || req.URL.Path != "/v1/collect" {
				t.Fatal("unexpected plugin URL")
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal("plugin request failed")
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("local HTTP status %d", resp.StatusCode)
			}
		}
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLUTO_INGEST_TOKEN", "inherited")
	t.Setenv("PLUTO_INGEST_URL", "unset")
	batches := runWithCollector(t, pluto.Plugin{
		Name: "demo", Command: []string{exe, "-test.run=^TestCommandTelemetry$", "--", marker},
		Jobs: []pluto.Job{{Type: "startup"}},
	})
	if len(batches) != 2 || batches[0].plugin != "demo" || batches[1].plugin != "demo" {
		t.Fatal("expected two batches from the command plugin")
	}
	metrics, logs := batches[0].metrics, batches[1].logs
	if len(metrics) != 1 || metrics[0].Name != "demo.items" ||
		len(metrics[0].GetGauge().GetDataPoints()) != 1 || metrics[0].GetGauge().DataPoints[0].GetAsInt() != 42 ||
		len(logs) != 1 || logs[0].GetBody().GetStringValue() != "done" {
		t.Fatal("unexpected command telemetry")
	}
	if os.Getenv("PLUTO_INGEST_TOKEN") != "inherited" || os.Getenv("PLUTO_INGEST_URL") != "unset" {
		t.Fatal("manager changed the parent environment")
	}
}

type exportBatch struct {
	plugin  string
	metrics []*metricspb.Metric
	logs    []*logspb.LogRecord
}

func runWithCollector(t *testing.T, plugins ...pluto.Plugin) []exportBatch {
	t.Helper()
	var mu sync.Mutex
	var batches []exportBatch
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-protobuf" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected OTLP headers or method")
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error("cannot read OTLP body")
			return
		}
		var res *resourcepb.Resource
		var b exportBatch
		switch r.URL.Path {
		case "/v1/metrics":
			var d metricspb.MetricsData
			if proto.Unmarshal(data, &d) != nil || len(d.ResourceMetrics) != 1 || len(d.ResourceMetrics[0].ScopeMetrics) != 1 {
				t.Error("invalid OTLP metrics")
				return
			}
			res, b.metrics = d.ResourceMetrics[0].Resource, d.ResourceMetrics[0].ScopeMetrics[0].Metrics
		case "/v1/logs":
			var d logspb.LogsData
			if proto.Unmarshal(data, &d) != nil || len(d.ResourceLogs) != 1 || len(d.ResourceLogs[0].ScopeLogs) != 1 {
				t.Error("invalid OTLP logs")
				return
			}
			res, b.logs = d.ResourceLogs[0].Resource, d.ResourceLogs[0].ScopeLogs[0].LogRecords
		default:
			t.Error("unexpected OTLP path")
			return
		}
		attrs := make(map[string]string)
		for _, kv := range res.GetAttributes() {
			attrs[kv.Key] = kv.Value.GetStringValue()
		}
		if attrs["service.name"] != "demo-service" {
			t.Error("missing configured service name")
		}
		b.plugin = attrs["pluto.plugin"]
		mu.Lock()
		batches = append(batches, b)
		mu.Unlock()
	}))
	defer collector.Close()
	resource := map[string]string{"service.name": "demo-service"}
	cfg := pluto.Config{
		Telemetry: &pluto.TelemetryConfig{Endpoint: collector.URL, Resource: resource},
		Plugins:   plugins,
	}
	m, err := pluto.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	resource["service.name"] = "changed"
	if err := m.StartAll(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := m.Status("")
		if err != nil {
			t.Fatal(err)
		}
		complete := 0
		for _, s := range rows {
			if s.Status == "running" {
				continue
			}
			if s.Status != "completed" || s.Jobs[0].LastResult != "success" {
				t.Fatalf("plugin %q failed: %+v", s.Name, s)
			}
			complete++
		}
		if complete == len(plugins) {
			mu.Lock()
			defer mu.Unlock()
			return batches
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("telemetry jobs did not complete")
	return nil
}
