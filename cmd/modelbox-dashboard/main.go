// Command modelbox-dashboard runs the modelbox dashboard: web UI, management
// API, OpenAI-compatible and native inference APIs, MCP endpoint (HTTP,
// MODELBOX_LISTEN) and the node control plane (gRPC + mTLS,
// MODELBOX_GRPC_LISTEN). Configuration: MODELBOX_* environment variables
// (docs/API.md).
//
// Subcommands: `version`, `healthcheck` (GET /healthz on the local listener,
// for container health checks without a shell).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"google.golang.org/grpc/credentials"

	"github.com/finn-freitag/modelbox/internal/dashboard/api"
	"github.com/finn-freitag/modelbox/internal/dashboard/auth"
	"github.com/finn-freitag/modelbox/internal/dashboard/catalogsvc"
	"github.com/finn-freitag/modelbox/internal/dashboard/config"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/events"
	"github.com/finn-freitag/modelbox/internal/dashboard/gateway"
	"github.com/finn-freitag/modelbox/internal/dashboard/mcpsrv"
	"github.com/finn-freitag/modelbox/internal/dashboard/nodeclient"
	"github.com/finn-freitag/modelbox/internal/dashboard/nodesrv"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/dashboard/ui"
	"github.com/finn-freitag/modelbox/internal/dashboard/version"
	"github.com/finn-freitag/modelbox/internal/pki"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version":
			fmt.Println(version.Version)
			return
		case "healthcheck":
			os.Exit(healthcheck())
		}
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "modelbox-dashboard:", err)
		os.Exit(1)
	}
}

func healthcheck() int {
	listen := os.Getenv("MODELBOX_LISTEN")
	if listen == "" {
		listen = ":8080"
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return 1
	}
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func newLogger(cfg *config.Config) *slog.Logger {
	var lvl slog.Level
	_ = lvl.UnmarshalText([]byte(cfg.LogLevel))
	opts := &slog.HandlerOptions{Level: lvl}
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}

func run() error {
	cfg, err := config.Load(nil)
	if err != nil {
		return err
	}
	log := newLogger(cfg)
	log.Info("starting modelbox dashboard", "version", version.Version, "public_url", cfg.PublicURL.String(), "ui", ui.Available())
	for _, w := range auth.TrustedProxyWarnings(cfg.TrustedProxies) {
		log.Warn(w)
	}
	if cfg.PublicURL.Scheme != "https" && !cfg.CookieSecure {
		log.Warn("MODELBOX_PUBLIC_URL is plain http: session cookies are not Secure and credentials travel unencrypted; use it only on localhost and put a TLS reverse proxy in front for remote access")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ca, err := pki.LoadOrCreateCA(filepath.Join(cfg.DataDir, "pki"))
	if err != nil {
		return fmt.Errorf("CA: %w", err)
	}
	log.Info("CA ready", "fingerprint", pki.FingerprintHex(ca.Cert.Raw))
	serverCert, err := ca.IssueServerCert(cfg.PublicHosts)
	if err != nil {
		return err
	}
	clientCert, err := ca.IssueDashboardClientCert()
	if err != nil {
		return err
	}
	serverStore, clientStore := pki.NewCertStore(serverCert), pki.NewCertStore(clientCert)

	dbCtx, cancel := context.WithTimeout(ctx, cfg.DBConnectTimeout)
	st, err := store.Open(dbCtx, cfg.DatabaseURL)
	cancel()
	if err != nil {
		return err
	}
	defer st.Close()

	cat, err := catalogsvc.New(cfg.CatalogURLs, log.With("component", "catalog"))
	if err != nil {
		return err
	}
	if len(cfg.CatalogURLs) > 0 {
		go cat.Reload(ctx)
	}
	broker := events.New()
	c, err := core.New(ctx, st, cat, broker, ca, cfg, log.With("component", "core"))
	if err != nil {
		return err
	}
	if err := c.Bootstrap(ctx); err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}

	nodes := nodeclient.New(ca.Cert, clientStore, func(ctx context.Context, nodeID, serial string) bool {
		n, err := st.Q().GetNode(ctx, nodeID)
		return err == nil && n.SerialAccepted(serial, time.Now(), core.RenewalGrace)
	})
	c.OnNodeChanged = nodes.Invalidate
	usage := gateway.NewUsage(st, log.With("component", "usage"))
	gw := gateway.New(c, nodes, cfg, log.With("component", "gateway"), usage)
	mcpServer := mcpsrv.New(c, gw, log.With("component", "mcp"), cfg.Origin(), cfg.MaxInferenceBodyBytes)
	router := api.New(c, gw, mcpServer.Handler(), ui.Handler(), cfg, log.With("component", "http"))

	// No global ReadTimeout/WriteTimeout: inference and event streams run for
	// minutes. Request bodies get per-route read deadlines instead
	// (httpx.BodyDeadline); headers must arrive within 10 s.
	httpSrv := &http.Server{Addr: cfg.Listen, Handler: router, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		MaxHeaderBytes: 64 << 10, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug)}
	ns := nodesrv.New(c, log.With("component", "grpc"))
	grpcSrv := ns.GRPCServer(credentials.NewTLS(pki.DashboardGRPCServerTLS(ca.Cert, serverStore)))
	lis, err := net.Listen("tcp", cfg.GRPCListen)
	if err != nil {
		return fmt.Errorf("gRPC listen: %w", err)
	}

	go c.Run(ctx)
	go usage.Run(ctx, 30*time.Second)
	go rotateCerts(ctx, log, ca, cfg, serverStore, clientStore)

	errc := make(chan error, 2)
	go func() {
		log.Info("gRPC control plane listening", "addr", cfg.GRPCListen)
		errc <- grpcSrv.Serve(lis)
	}()
	go func() {
		log.Info("HTTP listening", "addr", cfg.Listen)
		if err := httpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	select {
	case <-ctx.Done():
	case err := <-errc:
		log.Error("server failed", "err", err)
		stop()
	}
	log.Info("shutting down")
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	_ = httpSrv.Shutdown(sctx)
	done := make(chan struct{})
	go func() { grpcSrv.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-sctx.Done():
		grpcSrv.Stop()
	}
	usage.Flush(sctx)
	return nil
}

// rotateCerts re-issues the dashboard server/client certificates daily so a
// long-running dashboard never serves an expired certificate.
func rotateCerts(ctx context.Context, log *slog.Logger, ca *pki.CA, cfg *config.Config, server, client *pki.CertStore) {
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if c, err := ca.IssueServerCert(cfg.PublicHosts); err == nil {
			server.Set(c)
		} else {
			log.Error("rotate server certificate", "err", err)
		}
		if c, err := ca.IssueDashboardClientCert(); err == nil {
			client.Set(c)
		} else {
			log.Error("rotate client certificate", "err", err)
		}
	}
}
