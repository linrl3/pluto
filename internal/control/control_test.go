package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linrl3/pluto"
)

// macOS test directories can exceed the Unix socket path limit.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pluto-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "run", "pluto.sock")
}

func TestListen(t *testing.T) {
	path := socketPath(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	for file, mode := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700} {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("expected %s mode %o, got %v, %v", file, mode, info, err)
		}
	}
	if other, err := Listen(path); err == nil {
		other.Close()
		t.Fatal("second listener replaced the active socket")
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket not removed on close: %v", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if other, err := Listen(path); err == nil {
		other.Close()
		t.Fatal("accepted a shared directory")
	}
}

func TestPreserveReplacement(t *testing.T) {
	path := socketPath(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if other, err := Listen(path); err == nil {
		other.Close()
		t.Fatal("replaced an ordinary file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Fatalf("replacement changed: %q, %v", data, err)
	}
}

type testManager struct{}

func (testManager) Start(name string) error {
	if name != "a+b" {
		return fmt.Errorf("%s: %w", name, pluto.ErrNotFound)
	}
	return nil
}
func (testManager) Stop(string) error { return errors.New("failed to stop") }
func (testManager) Status(name string) ([]pluto.PluginStatus, error) {
	return []pluto.PluginStatus{{Name: name, Jobs: []pluto.JobStatus{{Index: 1}}}}, nil
}

func TestControl(t *testing.T) {
	path := socketPath(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: Handler(testManager{}, "dev")}
	go server.Serve(ln)
	defer server.Close()

	for _, tc := range []struct{ action, name, want, wantErr string }{
		{"ping", "", "pong!\n", ""},
		{"version", "", "dev\n", ""},
		{"list", "a+b", `{"name":"a+b","status":""}`, ""},
		{"listjob", "", `"jobs":[{"index":1`, ""},
		{"start", "a+b", "ok\n", ""},
		{"start", "", "", "400 Bad Request"},
		{"start", "unknown", "", "404 Not Found"},
		{"stop", "a+b", "", "500 Internal Server Error"},
		{"invalid", "", "", "unknown action"},
	} {
		body, err := Request(context.Background(), path, tc.action, tc.name)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%s: expected error containing %q, got %v", tc.action, tc.wantErr, err)
			}
		} else if err != nil || !strings.Contains(string(body), tc.want) {
			t.Errorf("%s: expected %q, got %q, %v", tc.action, tc.want, body, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Request(ctx, path, "ping", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("request ignored cancellation: %v", err)
	}
}

func TestMutationsRequirePost(t *testing.T) {
	h := Handler(testManager{}, "dev")
	for _, action := range []string{"start", "stop"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/plugin/"+action+"?plugin=a", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: got %d", action, w.Code)
		}
	}
}
