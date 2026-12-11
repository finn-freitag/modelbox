//go:build integration

// Package integration contains end-to-end tests of the dashboard against a
// real PostgreSQL (throwaway postgres:17-alpine container on a random port,
// removed afterwards) and a simulated node agent speaking real mTLS gRPC and
// HTTPS.
//
//	go test -tags integration ./internal/dashboard/integration/
//
// Environment: MODELBOX_TEST_DATABASE_URL (use an existing server; each test
// creates its own database), MODELBOX_TEST_DOCKER (docker command, default
// "docker", e.g. "sudo docker").
package integration

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/finn-freitag/modelbox/internal/dashboard/api"
	"github.com/finn-freitag/modelbox/internal/dashboard/catalogsvc"
	"github.com/finn-freitag/modelbox/internal/dashboard/config"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/events"
	"github.com/finn-freitag/modelbox/internal/dashboard/gateway"
	"github.com/finn-freitag/modelbox/internal/dashboard/mcpsrv"
	"github.com/finn-freitag/modelbox/internal/dashboard/nodeclient"
	"github.com/finn-freitag/modelbox/internal/dashboard/nodesrv"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/pki"
)

var (
	baseURL string
	cleanup func()
)

func TestMain(m *testing.M) {
	baseURL = os.Getenv("MODELBOX_TEST_DATABASE_URL")
	if baseURL == "" {
		var err error
		baseURL, cleanup, err = startPostgres()
		if err != nil {
			fmt.Fprintln(os.Stderr, "integration: cannot start postgres:", err)
			os.Exit(1)
		}
	}
	code := m.Run()
	if cleanup != nil {
		cleanup()
	}
	os.Exit(code)
}

func dockerCmd(args ...string) *exec.Cmd {
	d := strings.Fields(os.Getenv("MODELBOX_TEST_DOCKER"))
	if len(d) == 0 {
		d = []string{"docker"}
	}
	return exec.Command(d[0], append(d[1:], args...)...)
}

func startPostgres() (string, func(), error) {
	name := fmt.Sprintf("mbx-it-%d", time.Now().UnixNano())
	out, err := dockerCmd("run", "-d", "--rm", "--name", name, "-e", "POSTGRES_PASSWORD=test",
		"--tmpfs", "/var/lib/postgresql/data", "-p", "127.0.0.1::5432", "postgres:17-alpine").CombinedOutput()
	if err != nil {
		return "", nil, fmt.Errorf("%v: %s", err, out)
	}
	// -v: also remove anonymous volumes (rm -f alone leaks them).
	stop := func() { _ = dockerCmd("rm", "-f", "-v", name).Run() }
	out, err = dockerCmd("port", name, "5432/tcp").Output()
	if err != nil {
		stop()
		return "", nil, err
	}
	hostPort := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	u := "postgres://postgres:test@" + hostPort + "/postgres?sslmode=disable"
	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := pgx.Connect(ctx, u)
		if err == nil {
			err = conn.Ping(ctx)
			conn.Close(ctx)
		}
		cancel()
		if err == nil {
			return u, stop, nil
		}
		if time.Now().After(deadline) {
			stop()
			return "", nil, fmt.Errorf("postgres not ready: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

var dbSeq struct {
	sync.Mutex
	n int
}

// newDatabase creates a fresh database and returns its URL.
func newDatabase(t *testing.T) string {
	t.Helper()
	dbSeq.Lock()
	dbSeq.n++
	name := fmt.Sprintf("mbx_%d_%d", time.Now().UnixNano(), dbSeq.n)
	dbSeq.Unlock()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(baseURL)
	u.Path = "/" + name
	return u.String()
}

// env is a running dashboard.
type env struct {
	t        *testing.T
	cfg      *config.Config
	store    *store.Store
	core     *core.Core
	ca       *pki.CA
	http     *httptest.Server
	grpcAddr string
	usage    *gateway.Usage
	ns       *nodesrv.Server
	api      *api.API
	gw       *gateway.Gateway
}

const adminEmail, adminPassword = "admin@example.com", "correct horse battery staple"

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if os.Getenv("MODELBOX_TEST_LOG") != "" {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	st, err := store.Open(ctx, newDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	// The httptest server URL is only known after start; use a fixed origin
	// and send it explicitly in requests.
	pu, _ := url.Parse("http://dashboard.test")
	cfg := &config.Config{PublicURL: pu, DataDir: t.TempDir(), AdminEmail: adminEmail, AdminPassword: adminPassword,
		SessionIdle: time.Hour, SessionAbsolute: 24 * time.Hour, MaxBodyBytes: 1 << 20, MaxInferenceBodyBytes: 8 << 20,
		MaxUploadBytes: 8 << 20, InferenceTimeout: 30 * time.Second, GRPCEndpoint: "127.0.0.1:7443"}
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalogsvc.New(nil, log)
	if err != nil {
		t.Fatal(err)
	}
	c, err := core.New(ctx, st, cat, events.New(), ca, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	clientCert, _ := ca.IssueDashboardClientCert()
	nodes := nodeclient.New(ca.Cert, pki.NewCertStore(clientCert), func(ctx context.Context, nodeID, serial string) bool {
		n, err := st.Q().GetNode(ctx, nodeID)
		return err == nil && n.SerialAccepted(serial, time.Now(), core.RenewalGrace)
	})
	c.OnNodeChanged = nodes.Invalidate
	usage := gateway.NewUsage(st, log)
	gw := gateway.New(c, nodes, cfg, log, usage)
	gw.KeepAlive = time.Second
	m := mcpsrv.New(c, gw, log, cfg.Origin(), 8<<20)
	router := api.New(c, gw, m.Handler(), nil, cfg, log)
	router.KeepAlive = 200 * time.Millisecond
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	serverCert, err := ca.IssueServerCert([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	ns := nodesrv.New(c, log)
	ns.PingInterval = 200 * time.Millisecond
	ns.Timeout = 3 * time.Second
	ns.ConnectBurst = 1000 // tests reconnect a lot; TestConnectRateLimit lowers it
	gs := ns.GRPCServer(credentials.NewTLS(pki.DashboardGRPCServerTLS(ca.Cert, pki.NewCertStore(serverCert))))
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go gs.Serve(lis)
	t.Cleanup(gs.Stop)
	return &env{t: t, cfg: cfg, store: st, core: c, ca: ca, http: srv, grpcAddr: lis.Addr().String(), usage: usage, ns: ns, api: router, gw: gw}
}

// adminActor returns an actor for the bootstrap admin.
func (e *env) adminActor() core.Actor {
	u, err := e.store.Q().GetUserByEmail(context.Background(), adminEmail)
	if err != nil {
		e.t.Fatal(err)
	}
	return core.Actor{P: core.Principal(u, nil, ""), IP: "127.0.0.1"}
}

// enrollToken creates an enrollment token.
func (e *env) enrollToken() string {
	_, tok, err := e.core.CreateEnrollToken(context.Background(), e.adminActor(), core.EnrollTokenInput{Name: "t"})
	if err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func grpcConn(t *testing.T, addr string, tlsCfg credentials.TransportCredentials) *grpc.ClientConn {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(tlsCfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// client is a cookie-jar HTTP client that sends the CSRF header and Origin.
type client struct {
	t      *testing.T
	base   string
	origin string
	hc     *http.Client
	bearer string
	csrf   bool
}

func (e *env) client() *client {
	jar := newJar()
	return &client{t: e.t, base: e.http.URL, origin: e.cfg.Origin(), hc: &http.Client{Jar: jar, Timeout: 30 * time.Second}, csrf: true}
}
