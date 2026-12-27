package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestExportWireFormat(t *testing.T) {
	logs := &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{SchemaUrl: "test"}}}
	sum := &metricspb.Sum{AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE}
	metrics := &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{
			Metrics: []*metricspb.Metric{{Name: "counter", Data: &metricspb.Metric_Sum{Sum: sum}}},
		}},
	}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		switch r.URL.Path {
		case "/prefix/v1/logs":
			if r.Header.Get("Content-Type") != "application/x-protobuf" || r.Header.Get("Authorization") != "Bearer token" {
				t.Error("invalid protobuf headers")
			}
			var got logspb.LogsData
			if proto.Unmarshal(body, &got) != nil || !proto.Equal(&got, logs) {
				t.Error("incorrect protobuf payload")
			}
			w.Header().Set("Content-Type", "application/x-protobuf")
		case "/prefix/v1/metrics":
			if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "" {
				t.Error("invalid JSON headers")
			}
			var compact bytes.Buffer
			if json.Compact(&compact, body) != nil || !strings.Contains(compact.String(), `"aggregationTemporality":2`) || !strings.Contains(compact.String(), `"resourceMetrics":`) {
				t.Errorf("expected a numeric enum and camelCase fields, got %s", body)
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, "{}")
		default:
			t.Errorf("path = %s", r.URL.Path)
		}
	}))
	defer server.Close()

	base := server.URL + "/prefix/"
	if err := export(context.Background(), server.Client(), base, "", "Bearer token", "logs", logs); err != nil {
		t.Fatal(err)
	}
	if err := export(context.Background(), server.Client(), base, "http/json", "", "metrics", metrics); err != nil {
		t.Fatal(err)
	}
}

func TestExportResponse(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, body string
		want                 error
	}{
		{"log rejection", "http/json", `{"partialSuccess":{"rejectedLogRecords":"2","errorMessage":"secret"}}`, errPartialRejection},
		{"metric rejection", "http/json", `{"partialSuccess":{"rejectedDataPoints":1}}`, errPartialRejection},
		{"warning", "http/json", `{"partialSuccess":{"rejectedDataPoints":"0","errorMessage":"warning"}}`, nil},
		{"malformed JSON", "http/json", "secret", errInvalidResponse},
		{"protobuf rejection", "http/protobuf", "\x0a\x02\x08\x01", errPartialRejection},
		{"protobuf warning", "", "\x0a\x04\x12\x02ok", nil},
		{"unknown protobuf field", "", "\x10\x01", nil},
		{"truncated response", "", "\x0a\x03\x08\x01", errInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", r.Header.Get("Content-Type"))
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			err := export(context.Background(), server.Client(), server.URL, tc.protocol, "", "metrics", &metricspb.MetricsData{})
			if !errors.Is(err, tc.want) || calls.Load() != 1 {
				t.Fatalf("error = %v, requests = %d", err, calls.Load())
			}
		})
	}
}

func TestExportRetry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		after     string
		wantCalls int32
		success   bool
	}{
		{"recover", 503, "0", 2, true},
		{"read timeout", 408, "", 2, true},
		{"gateway timeout", 504, "", 2, true},
		{"exhaust attempts", 429, "", 3, false},
		{"past deadline", 502, "120", 1, false},
		{"bad request", 400, "", 1, false},
		{"permanent error", 500, "", 1, false},
		{"unexpected 2xx", 204, "", 1, false},
		{"oversized response", 200, "", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				if calls.Add(1) > 1 && tc.success {
					io.WriteString(w, "{}")
					return
				}
				w.Header().Set("Retry-After", tc.after)
				w.WriteHeader(tc.status)
				if tc.status == 200 {
					io.WriteString(w, strings.Repeat(" ", maxResponse)+"{}")
				} else {
					io.WriteString(w, "secret")
				}
			}))
			defer server.Close()
			err := export(context.Background(), server.Client(), server.URL+"/secret", "http/json", "secret", "metrics", &metricspb.MetricsData{})
			if (err == nil) != tc.success || calls.Load() != tc.wantCalls {
				t.Fatalf("error = %v, requests = %d", err, calls.Load())
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatal("error leaked sensitive information")
			}
		})
	}
}

func TestExportDisconnect(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "{}" {
			t.Error("missing OTLP payload")
		}
		if calls.Add(1) == 1 {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}")
	}))
	defer server.Close()
	err := export(context.Background(), server.Client(), server.URL, "http/json", "", "metrics", &metricspb.MetricsData{})
	if err != nil || calls.Load() != 2 {
		t.Fatalf("error = %v, requests = %d", err, calls.Load())
	}
}

func TestExportCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	err := export(ctx, server.Client(), server.URL, "", "", "metrics", &metricspb.MetricsData{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}

func TestOTLPRetryAfter(t *testing.T) {
	if retryAfter("3") != 3*time.Second || retryAfter("-1") != 0 || retryAfter("18446744073709551615") != exportTimeout {
		t.Fatal("unexpected Retry-After delay")
	}
	date := time.Now().UTC().Add(time.Minute).Format(http.TimeFormat)
	if d := retryAfter(date); d < 55*time.Second || d > time.Minute {
		t.Fatalf("Retry-After date yielded %s", d)
	}
}

func TestUnexpectedResponseType(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
	}))
	defer server.Close()
	if err := export(context.Background(), server.Client(), server.URL, "", "", "metrics", &metricspb.MetricsData{}); !errors.Is(err, errInvalidResponse) {
		t.Fatalf("expected mismatched response failure, got %v", err)
	}
}
