package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"time"
)

const (
	collectPath = "/v1/collect"
	maxBody     = 1 << 20
	maxInflight = 8
)

// Server authenticates local plugins and acknowledges a batch only after export.
type Server struct {
	cfg           Config
	logger        *slog.Logger
	url           string
	tokens        map[string]string
	plugins       map[string]string
	authorization string
	slots         chan struct{}
	httpServer    *http.Server
	client        *http.Client
	cancel        context.CancelFunc
	done          chan struct{}
}

func NewServer(cfg Config, names []string, logger *slog.Logger) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	header, err := readAuthorization(cfg.AuthorizationFile)
	if err != nil {
		return nil, err
	}
	cfg.Resource = maps.Clone(cfg.Resource)
	if cfg.Listen == "" {
		cfg.Listen = defaultListen
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:           cfg,
		logger:        logger,
		authorization: header,
		slots:         make(chan struct{}, maxInflight),
		done:          make(chan struct{}),
		tokens:        make(map[string]string),
		plugins:       make(map[string]string),
		// Keep observations and credentials off ambient proxies and redirects.
		client: &http.Client{
			Transport: &http.Transport{
				IdleConnTimeout:        30 * time.Second,
				MaxIdleConnsPerHost:    maxInflight,
				MaxResponseHeaderBytes: 64 << 10,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       15 * time.Second,
		},
	}
	for _, name := range names {
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		token := hex.EncodeToString(raw[:])
		s.tokens[name] = token
		s.plugins["Bearer "+token] = name
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	s.url = "http://" + ln.Addr().String() + collectPath
	base, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.httpServer = &http.Server{
		Handler:           http.HandlerFunc(s.collect),
		BaseContext:       func(net.Listener) context.Context { return base },
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	go func() {
		defer close(s.done)
		if err := s.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("telemetry listener stopped", "error", err)
		}
	}()
	logger.Info("telemetry listening", "address", ln.Addr().String())
	return s, nil
}

func (s *Server) Close() {
	s.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if s.httpServer.Shutdown(ctx) != nil {
		s.httpServer.Close()
	}
	<-s.done
	s.client.CloseIdleConnections()
}

// Env returns the local credentials for one child process.
func (s *Server) Env(name string) []string {
	return []string{"PLUTO_INGEST_URL=" + s.url, "PLUTO_INGEST_TOKEN=" + s.tokens[name]}
}

func (s *Server) collect(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != collectPath {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	name, ok := s.plugins[r.Header.Get("Authorization")]
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
		return
	}
	b, valid := decodeBatch(body)
	if !valid {
		http.Error(w, "invalid observation batch", http.StatusBadRequest)
		return
	}
	signal, data, err := convert(b, s.cfg.resource(name), time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := export(r.Context(), s.client, s.cfg.Endpoint, s.cfg.Protocol, s.authorization, signal, data); err != nil {
		s.logger.Error("telemetry export failed", "plugin", name, "signal", signal, "error", err)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
