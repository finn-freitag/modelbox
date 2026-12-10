// Command modelbox-node is the modelbox node agent. It enrolls with the
// dashboard, keeps a control stream open, makes the local AI drivers
// (ollama, whisper.cpp) match the desired deployments and serves the mTLS
// inference proxy the dashboard calls.
//
// Usage:
//
//	modelbox-node [-config /etc/modelbox/node.yaml]
//	modelbox-node -version
//	modelbox-node -healthcheck   # exit 0 if the local /healthz answers (for Docker HEALTHCHECK)
//
// Environment: MODELBOX_NODE_CONFIG (config path), MODELBOX_NODE_LOG_FORMAT
// (text|json), MODELBOX_NODE_LOG_LEVEL (debug|info|warn|error) and the
// MODELBOX_NODE_* overrides documented in internal/node.Config.ApplyEnv.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/finn-freitag/modelbox/internal/node"
)

// version is set via -ldflags "-X main.version=...".
var version = "dev"

const defaultConfigPath = "/etc/modelbox/node.yaml"

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("modelbox-node", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", envOr("MODELBOX_NODE_CONFIG", defaultConfigPath), "path to node.yaml")
	showVersion := fs.Bool("version", false, "print version and exit")
	healthcheck := fs.Bool("healthcheck", false, "query the local health endpoint and exit 0 if healthy")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stderr, "modelbox-node", version)
		return 0
	}
	if *healthcheck {
		return checkHealth(envOr("MODELBOX_NODE_HEALTH_LISTEN", node.DefaultHealthListen), stderr)
	}

	log := newLogger(stderr, os.Getenv("MODELBOX_NODE_LOG_FORMAT"), os.Getenv("MODELBOX_NODE_LOG_LEVEL"))
	// A missing file is fine only for the default path (env-only config).
	cfg, err := node.LoadConfig(*cfgPath, *cfgPath == defaultConfigPath, os.Environ())
	if err != nil {
		log.Error("invalid configuration", "err", err)
		return 1
	}
	agent, err := node.New(cfg, log, version)
	if err != nil {
		log.Error("cannot start agent", "err", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := agent.Run(ctx); err != nil {
		log.Error("agent stopped", "err", err)
		return 1
	}
	return 0
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func newLogger(w io.Writer, format, level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: lvl}
	if strings.EqualFold(format, "json") {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

func checkHealth(addr string, stderr io.Writer) int {
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		fmt.Fprintln(stderr, "unhealthy:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "unhealthy: HTTP", resp.StatusCode)
		return 1
	}
	return 0
}
