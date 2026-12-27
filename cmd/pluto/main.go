// Command pluto runs a foreground agent or controls it over a private Unix socket.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/linrl3/pluto"
	"github.com/linrl3/pluto/internal/control"
)

var version = "dev"

const usage = `Usage:
  pluto check   [-c pluto.yaml]
  pluto server  [-c pluto.yaml] [--socket PATH] [--ephemeral]
  pluto list    [-p NAME] [--json] [--socket PATH]
  pluto listjob [-p NAME] [--json] [--socket PATH]
  pluto start   -p NAME [--socket PATH]
  pluto stop    -p NAME [--socket PATH]
  pluto ping    [--socket PATH]
  pluto version [--socket PATH]
  pluto --version

Use "pluto COMMAND -h" for command options. "version" queries the running agent.
`

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "pluto:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	action := args[0]
	fs := flag.NewFlagSet("pluto "+action, flag.ContinueOnError)
	var config, name, socket string
	var raw, ephemeral bool
	switch action {
	case "-h", "--help", "help":
		fmt.Print(usage)
		return nil
	case "--version":
		fmt.Println(version)
		return nil
	case "check", "server":
		fs.StringVar(&config, "config", "pluto.yaml", "YAML configuration file")
		fs.StringVar(&config, "c", "pluto.yaml", "alias for --config")
		if action == "server" {
			fs.BoolVar(&ephemeral, "ephemeral", false, "ignore saved switches and keep changes in memory")
		}
	case "list", "listjob", "start", "stop":
		fs.StringVar(&name, "plugin", "", "plugin name")
		fs.StringVar(&name, "p", "", "alias for --plugin")
		if action == "list" || action == "listjob" {
			fs.BoolVar(&raw, "json", false, "print JSON")
		}
	case "ping", "version":
	default:
		return fmt.Errorf("unknown command %q (see pluto --help)", action)
	}
	if action != "check" {
		fs.StringVar(&socket, "socket", "", "Unix socket (default $HOME/.pluto/pluto.sock)")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%s: unexpected positional arguments", action)
	}
	if (action == "start" || action == "stop") && name == "" {
		return fmt.Errorf("%s requires -p NAME", action)
	}
	if action != "check" && socket == "" {
		var err error
		socket, err = control.DefaultSocket()
		if err != nil {
			return err
		}
	}
	if action == "check" || action == "server" {
		cfg, err := pluto.Load(config)
		if err != nil {
			return err
		}
		if action == "check" {
			fmt.Printf("Configuration OK (plugins=%d)\n", len(cfg.Plugins))
			return nil
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)
		defer stop()
		return serve(ctx, cfg, socket, ephemeral)
	}
	body, err := control.Request(context.Background(), socket, action, name)
	if err != nil {
		return err
	}
	if (action == "list" || action == "listjob") && !raw {
		return printTable(body, action == "listjob")
	}
	_, err = os.Stdout.Write(body)
	return err
}

func printTable(body []byte, jobs bool) error {
	var rows []pluto.PluginStatus
	if err := json.Unmarshal(body, &rows); err != nil {
		return err
	}
	stamp := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.Format(time.RFC3339)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	if jobs {
		fmt.Fprintln(w, "PLUGIN\tJOB\tTYPE\tSTATUS\tLAST START\tRESULT")
	} else {
		fmt.Fprintln(w, "PLUGIN\tSTATUS\tLAST START")
	}
	for _, p := range rows {
		if !jobs {
			fmt.Fprintf(w, "%s\t%s\t%s\n", p.Name, p.Status, stamp(p.LastStart))
			continue
		}
		for _, j := range p.Jobs {
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%s\n", p.Name, j.Index, j.Type, j.Status, stamp(j.LastStart), j.LastResult)
		}
	}
	return w.Flush()
}

func serve(ctx context.Context, cfg pluto.Config, socket string, ephemeral bool) error {
	ln, err := control.Listen(socket)
	if err != nil {
		return err
	}
	defer ln.Close()

	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	path := ln.Addr().String() + ".state.json"
	if ephemeral {
		path = ""
	}
	a, err := newAgent(cfg, path, logger)
	if err != nil {
		return err
	}
	defer a.Close()
	if ctx.Err() != nil {
		return nil
	}
	if err := a.StartAll(); err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           control.Handler(a, version),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	logger.Info("listening", "socket", socket)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// Keep the socket reserved until all process groups have stopped.
		a.Close()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			srv.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
