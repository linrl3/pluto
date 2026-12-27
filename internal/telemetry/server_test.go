package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestConfig(t *testing.T) {
	const base = "https://collector.example.org:4318/ingest/"
	for _, c := range []Config{
		{Endpoint: base}, {Endpoint: base, Listen: "[::1]:0", Protocol: "http/json"},
		{Endpoint: base, Listen: "127.0.0.1:1234", Protocol: "http/protobuf", AuthorizationFile: "auth"},
		{Endpoint: "http://[::1]:4318", AuthorizationFile: "auth"},
	} {
		if err := c.Validate(); err != nil {
			t.Error(err)
		}
	}
	for _, c := range []Config{
		{}, {Endpoint: "/bad"}, {Endpoint: "http://:123"}, {Endpoint: "https://x:0"}, {Endpoint: "https://x:99999"},
		{Endpoint: base + "v1/metrics/"}, {Endpoint: base + "v1/logs"}, {Endpoint: base + "?private"}, {Endpoint: base + "#private"},
		{Endpoint: "http://user:private@x"}, {Endpoint: "grpc://example.org"},
		{Endpoint: "http://example.org", AuthorizationFile: "auth"},
		{Endpoint: base, Protocol: "grpc"}, {Endpoint: base, Listen: ":8000"}, {Endpoint: base, Listen: "[::]:123"},
		{Endpoint: base, Listen: "localhost:80"}, {Endpoint: base, Listen: "127.0.0.1"},
		{Endpoint: base, Resource: map[string]string{"pluto.plugin": "other"}},
		{Endpoint: base, Resource: map[string]string{"service.name": " "}},
	} {
		if err := c.Validate(); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("unsafe or accepted config: %+v", c)
		}
	}
}

func TestAuthorizationFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "auth")
	if _, err := readAuthorization(dir); err == nil {
		t.Fatal("accepted directory")
	}
	for _, data := range []string{"", " ", "Bearer private\nX-Other: value", strings.Repeat("x", 8193)} {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readAuthorization(file); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("invalid header handling")
		}
	}
}

func newReceiver(t *testing.T, c Config, logs io.Writer) *Server {
	t.Helper()
	s, err := NewServer(c, []string{"one", "two"}, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestIngestRejections(t *testing.T) {
	var seen atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen.Add(1) }))
	defer backend.Close()
	s := newReceiver(t, Config{Endpoint: backend.URL}, io.Discard)
	good := "Bearer " + s.tokens["one"]
	const data = `{"metrics":[{"name":"a","value":1}]}`
	for _, tc := range []struct {
		method, auth, content, body string
		status                      int
	}{
		{"GET", good, "application/json", data, 405},
		{"POST", "", "application/json", data, 401},
		{"POST", "Bearer invalid", "application/json", data, 401},
		{"POST", good, "text/plain", data, 415},
		{"POST", good, "application/json", data + data, 400},
		{"POST", good, "application/json", `{"plugin":"two","metrics":[{"name":"a","value":1}]}`, 400},
		{"POST", good, "application/json", `{"metrics":[{"name":"a","extra":1,"value":1}]}`, 400},
		{"POST", good, "application/json", `{"metrics":[{"name":"a","value":1}],"logs":[{"body":"private"}]}`, 400},
		{"POST", good, "application/json", "null", 400},
		{"POST", good, "application/json", `{"logs":[{"body":"x"}],"logs":[{"body":"y"}]}`, 400},
		{"POST", good, "application/json", `{"logs":[` + strings.Repeat(`{"body":"x"},`, maxBatch) + `{"body":"x"}]}`, 400},
		{"POST", good, "application/json", strings.Repeat(" ", maxBody+1), 413},
	} {
		req, err := http.NewRequest(tc.method, s.url, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", tc.content)
		req.Header.Set("Authorization", tc.auth)
		resp, err := s.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tc.status || bytes.Contains(body, []byte("private")) {
			t.Fatalf("status %d, expected %d and sanitized body", resp.StatusCode, tc.status)
		}
	}
	if seen.Load() != 0 {
		t.Error("invalid payload reached backend")
	}
}

func TestPluginIdentityAndUpstreamCredentials(t *testing.T) {
	const secret = "Bearer private"
	dir := t.TempDir()
	file := filepath.Join(dir, "header")
	if err := os.WriteFile(file, []byte(secret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := requests.Add(1)
		if r.Header.Get("Authorization") != secret || r.URL.Path != "/prefix/v1/logs" {
			t.Error("wrong OTLP destination or credentials")
		}
		raw, _ := io.ReadAll(r.Body)
		var data logspb.LogsData
		if protojson.Unmarshal(raw, &data) != nil || len(data.ResourceLogs) != 1 {
			t.Error("invalid logs")
			return
		}
		attrs := make(map[string]string)
		for _, kv := range data.ResourceLogs[0].Resource.Attributes {
			attrs[kv.Key] = kv.Value.GetStringValue()
		}
		if attrs["pluto.plugin"] != "two" || attrs["service.name"] != "pluto" {
			t.Error("missing resource attributes")
		}
		w.Header().Set("Content-Type", "application/json")
		switch count {
		case 1:
			io.WriteString(w, "{}")
		case 2:
			io.WriteString(w, `{"partialSuccess":{"rejectedLogRecords":"1","errorMessage":"private"}}`)
		default:
			w.Header().Set("Location", "/redirect")
			w.WriteHeader(307)
		}
	}))
	defer backend.Close()
	var logs bytes.Buffer
	s := newReceiver(t, Config{Endpoint: backend.URL + "/prefix", Protocol: "http/json", AuthorizationFile: file}, &logs)
	if s.tokens["one"] == "" || s.tokens["one"] == s.tokens["two"] || strings.Contains(strings.Join(s.Env("two"), " "), "private") {
		t.Fatal("unsafe plugin credentials")
	}
	for i := 0; i < 3; i++ {
		err := s.send(context.Background(), "two", Batch{Logs: []Log{{Body: "private"}}})
		if (i == 0 && err != nil) || (i > 0 && (err == nil || !strings.Contains(err.Error(), "502"))) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	s.Close()
	if requests.Load() != 3 || strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), s.tokens["two"]) {
		t.Fatal("unexpected retry, redirect or private log data")
	}
}

func TestCloseCancelsBlockedExport(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(5 * time.Second):
			t.Error("export was not canceled")
		}
	}))
	defer backend.Close()
	s := newReceiver(t, Config{Endpoint: backend.URL}, io.Discard)
	// Leave room for one real request. A further request must fail immediately.
	for i := 1; i < maxInflight; i++ {
		s.slots <- struct{}{}
	}
	batch := Batch{Logs: []Log{{Body: "test"}}}
	result := make(chan error, 1)
	go func() { result <- s.send(context.Background(), "one", batch) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no OTLP request")
	}
	if err := s.send(context.Background(), "two", batch); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("unexpected result when full: %v", err)
	}
	s.Close()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream request still running")
	}
	if err := <-result; err == nil {
		t.Fatal("acknowledged canceled request")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(s.send(ctx, "one", batch), context.Canceled) {
		t.Fatal("lost cancellation")
	}
	addr := strings.TrimSuffix(strings.TrimPrefix(s.url, "http://"), collectPath)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
}

func (s *Server) send(ctx context.Context, name string, batch Batch) error {
	data, err := json.Marshal(batch)
	if err != nil {
		return errors.New("cannot encode observation batch")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.tokens[name])
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("local telemetry: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("local telemetry returned HTTP %d", resp.StatusCode)
	}
	return nil
}
