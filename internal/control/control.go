// Package control exposes the agent's local HTTP interface over a Unix socket.
package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/linrl3/pluto"
)

type Manager interface {
	Start(string) error
	Stop(string) error
	Status(string) ([]pluto.PluginStatus, error)
}

func Handler(m Manager, version string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "pong!")
	})
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, version)
	})
	list := func(w http.ResponseWriter, r *http.Request) {
		rows, err := m.Status(r.URL.Query().Get("plugin"))
		if err != nil {
			writeError(w, err)
			return
		}
		if r.URL.Path == "/plugin/list" {
			rows = append([]pluto.PluginStatus{}, rows...)
			for i := range rows {
				rows[i].Jobs = nil
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rows)
	}
	mux.HandleFunc("GET /plugin/list", list)
	mux.HandleFunc("GET /plugin/listjob", list)

	change := func(apply func(string) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			names := r.URL.Query()["plugin"]
			if len(names) != 1 || strings.TrimSpace(names[0]) == "" {
				http.Error(w, "exactly one plugin name is required", http.StatusBadRequest)
				return
			}
			if err := apply(names[0]); err != nil {
				writeError(w, err)
				return
			}
			fmt.Fprintln(w, "ok")
		}
	}
	mux.HandleFunc("POST /plugin/start", change(m.Start))
	mux.HandleFunc("POST /plugin/stop", change(m.Stop))
	return mux
}

func writeError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, pluto.ErrNotFound) {
		code = http.StatusNotFound
	}
	http.Error(w, err.Error(), code)
}

func Request(ctx context.Context, socket, action, name string) ([]byte, error) {
	method, path := http.MethodGet, "/plugin/"+action
	switch action {
	case "ping", "version":
		path = "/" + action
	case "list", "listjob":
	case "start", "stop":
		method = http.MethodPost
	default:
		return nil, fmt.Errorf("unknown action %q", action)
	}
	if name != "" {
		path += "?plugin=" + url.QueryEscape(name)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, nil)
	if err != nil {
		return nil, err
	}
	socket, err = filepath.Abs(socket)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return body, nil
}
