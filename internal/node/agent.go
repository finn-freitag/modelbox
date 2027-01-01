package node

import (
	"context"
	"crypto"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/ollama"
	_ "github.com/finn-freitag/modelbox/internal/drivers/rembg"      // register driver
	_ "github.com/finn-freitag/modelbox/internal/drivers/sdcpp"      // register driver
	_ "github.com/finn-freitag/modelbox/internal/drivers/whispercpp" // register driver
	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// Timing of the control session.
const (
	heartbeatInterval = 15 * time.Second
	renewCheckEvery   = 6 * time.Hour
	// silenceTimeout drops a session when the dashboard sent nothing (it
	// pings every 30 s) for this long.
	silenceTimeout = 90 * time.Second
	reconnectMin   = time.Second
	reconnectMax   = 30 * time.Second
	shutdownGrace  = 30 * time.Second
	probeTimeout   = 5 * time.Second
)

// Agent is the node agent.
type Agent struct {
	cfg          *Config
	log          *slog.Logger
	version      string
	advertiseURL string
	drivers      map[string]drivers.Driver
	hw           *HardwareProbe
	store        *StateStore
	rec          *Reconciler

	credsMu   sync.Mutex
	creds     *pki.NodeCredentials
	certStore *pki.CertStore
	renewKey  crypto.Signer // pending renewal key

	connected atomic.Bool
	enrolled  atomic.Bool
}

// New creates the agent and its drivers.
func New(cfg *Config, log *slog.Logger, version string) (*Agent, error) {
	adv, err := cfg.ResolveAdvertiseURL()
	if err != nil {
		return nil, err
	}
	a := &Agent{cfg: cfg, log: log, version: version, advertiseURL: adv, drivers: map[string]drivers.Driver{}}
	hc := &http.Client{}
	for _, name := range cfg.DriverNames() {
		n := cfg.Drivers[name]
		dataDir := filepath.Join(cfg.DataDir, "drivers", name)
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return nil, err
		}
		d, err := drivers.New(name, drivers.Env{Logger: log.With("driver", name), DataDir: dataDir, HTTPClient: hc}, &n)
		if err != nil {
			return nil, err
		}
		a.drivers[name] = d
	}
	a.hw = DefaultHardwareProbe(cfg.DiskPath)
	a.store = NewStateStore(cfg.DataDir)
	a.rec = NewReconciler(ReconcilerOptions{
		Logger: log.With("component", "reconciler"), Drivers: a.drivers, Store: a.store,
		Ceilings: cfg.Limits.Proto(), DiskFree: a.hw.DiskFree,
	})
	return a, nil
}

// Run runs the agent until ctx is cancelled, then shuts down gracefully.
func (a *Agent) Run(ctx context.Context) error {
	if err := os.MkdirAll(a.cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("data_dir: %w", err)
	}
	healthSrv, err := a.startHealth()
	if err != nil {
		return err
	}
	defer healthSrv.Close()

	a.log.Info("starting modelbox node agent", "version", a.version, "dashboard", a.cfg.Dashboard,
		"advertise_url", a.advertiseURL, "drivers", a.cfg.DriverNames())
	creds, err := LoadOrEnroll(ctx, a)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	a.creds = creds
	a.certStore = pki.NewCertStore(creds.TLSCertificate())
	a.enrolled.Store(true)
	a.log.Info("node identity", "node_id", creds.NodeID(), "cert_expires", creds.Cert.NotAfter.Format(time.RFC3339))

	if err := a.rec.Start(ctx, creds.NodeID()); err != nil {
		return err
	}
	defer a.rec.Stop()

	inf, err := a.startInference()
	if err != nil {
		return err
	}

	a.controlLoop(ctx)

	a.log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := inf.Shutdown(sctx); err != nil {
		_ = inf.Close()
	}
	return nil
}

// ---------------------------------------------------------------------------
// Servers
// ---------------------------------------------------------------------------

func (a *Agent) startHealth() (*http.Server, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{"status": "ok", "version": a.version, "enrolled": a.enrolled.Load(), "connected": a.connected.Load()}
		a.credsMu.Lock()
		if a.creds != nil {
			resp["node_id"] = a.creds.NodeID()
		}
		a.credsMu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)
	})
	ln, err := net.Listen("tcp", a.cfg.HealthListen)
	if err != nil {
		return nil, fmt.Errorf("health_listen: %w", err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return srv, nil
}

func (a *Agent) startInference() (*http.Server, error) {
	proxy := NewProxy(a.log.With("component", "proxy"), a.rec, a.drivers, a.cfg.MaxBodySize.Bytes(), a.cfg.RequestTimeout, nil)
	tlsCfg := pki.NodeInferenceServerTLS(a.creds.CA, a.certStore)
	srv := &http.Server{
		Handler:           proxy,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(a.log.Handler(), slog.LevelDebug),
	}
	ln, err := net.Listen("tcp", a.cfg.Listen)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	go func() {
		if err := srv.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Error("inference server stopped", "err", err)
		}
	}()
	a.log.Info("inference endpoint listening", "addr", ln.Addr().String())
	return srv, nil
}

// ---------------------------------------------------------------------------
// Control stream
// ---------------------------------------------------------------------------

func jitter(d time.Duration) time.Duration {
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

func (a *Agent) controlLoop(ctx context.Context) {
	backoff := reconnectMin
	for ctx.Err() == nil {
		start := time.Now()
		err := a.session(ctx)
		a.connected.Store(false)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = reconnectMin
		}
		switch status.Code(err) {
		case codes.Unauthenticated, codes.PermissionDenied:
			a.log.Error("dashboard rejected this node (revoked or deleted?); re-enroll with a new enroll_token if needed", "err", err)
			backoff = reconnectMax
		default:
			a.log.Warn("control stream ended", "err", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(jitter(backoff)):
		}
		backoff = min(backoff*2, reconnectMax)
	}
}

func (a *Agent) nodeCreds() *pki.NodeCredentials {
	a.credsMu.Lock()
	defer a.credsMu.Unlock()
	return a.creds
}

func (a *Agent) session(ctx context.Context) error {
	creds := a.nodeCreds()
	conn, err := grpc.NewClient(a.cfg.Dashboard,
		grpc.WithTransportCredentials(credentials.NewTLS(pki.ControlClientTLS(creds.CA, a.certStore))))
	if err != nil {
		return err
	}
	defer conn.Close()
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := modelboxv1.NewControlClient(conn).Connect(sctx)
	if err != nil {
		return err
	}

	hello := a.buildHello(sctx)
	if err := stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Hello{Hello: hello}}); err != nil {
		return fmt.Errorf("send hello: %w", err)
	}

	recv := make(chan *modelboxv1.DashboardMessage, 16)
	recvErr := make(chan error, 1)
	go func() {
		for {
			m, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			select {
			case recv <- m:
			case <-sctx.Done():
				return
			}
		}
	}()

	hb := time.NewTicker(heartbeatInterval)
	defer hb.Stop()
	renewT := time.NewTicker(renewCheckEvery)
	defer renewT.Stop()
	hbOut := make(chan *modelboxv1.Heartbeat, 1)
	var hbRunning atomic.Bool
	lastRecv := time.Now()
	welcomed := false
	a.renewKey = nil

	send := func(m *modelboxv1.AgentMessage) error {
		if err := stream.Send(m); err != nil {
			return fmt.Errorf("send: %w", err)
		}
		return nil
	}
	sendUpdates := func() error {
		for _, st := range a.rec.TakeUpdates() {
			if err := send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_DeploymentStatus{DeploymentStatus: st}}); err != nil {
				return err
			}
		}
		return nil
	}

	for {
		select {
		case <-ctx.Done():
			_ = stream.CloseSend()
			return ctx.Err()
		case err := <-recvErr:
			return err
		case m := <-recv:
			lastRecv = time.Now()
			if !welcomed {
				if _, ok := m.GetMsg().(*modelboxv1.DashboardMessage_Welcome); !ok {
					return fmt.Errorf("protocol error: first dashboard message is %T, want Welcome", m.GetMsg())
				}
				welcomed = true
				a.connected.Store(true)
				a.log.Info("connected to dashboard", "revision", m.GetWelcome().GetRevision(), "deployments", len(m.GetWelcome().GetDeployments()))
				if err := a.checkRenewal(send); err != nil {
					return err
				}
			}
			reply, err := a.handle(m)
			if err != nil {
				return err
			}
			if reply != nil {
				if err := send(reply); err != nil {
					return err
				}
			}
			if err := sendUpdates(); err != nil {
				return err
			}
		case <-a.rec.Updates():
			// Before Welcome the dirty flags stay set; they are sent
			// right after the Welcome has been applied.
			if welcomed {
				if err := sendUpdates(); err != nil {
					return err
				}
			}
		case <-hb.C:
			if time.Since(lastRecv) > silenceTimeout {
				return fmt.Errorf("no message from dashboard for %s", silenceTimeout)
			}
			if welcomed && hbRunning.CompareAndSwap(false, true) {
				go func() {
					defer hbRunning.Store(false)
					h := a.buildHeartbeat(sctx)
					select {
					case hbOut <- h:
					case <-sctx.Done():
					}
				}()
			}
		case h := <-hbOut:
			if err := send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Heartbeat{Heartbeat: h}}); err != nil {
				return err
			}
		case <-renewT.C:
			if welcomed {
				if err := a.checkRenewal(send); err != nil {
					return err
				}
			}
		}
	}
}

// handle applies one dashboard message; it may return a reply.
func (a *Agent) handle(m *modelboxv1.DashboardMessage) (*modelboxv1.AgentMessage, error) {
	switch msg := m.GetMsg().(type) {
	case *modelboxv1.DashboardMessage_Welcome:
		w := msg.Welcome
		if id := w.GetNodeId(); id != "" && id != a.nodeCreds().NodeID() {
			return nil, fmt.Errorf("welcome for node %s, but this node is %s", id, a.nodeCreds().NodeID())
		}
		a.rec.Welcome(w)
	case *modelboxv1.DashboardMessage_Apply:
		a.log.Info("apply", "revision", msg.Apply.GetRevision(), "deployment", msg.Apply.GetDeployment().GetId(), "slug", msg.Apply.GetDeployment().GetSlug())
		a.rec.Apply(msg.Apply)
	case *modelboxv1.DashboardMessage_Remove:
		a.log.Info("remove", "revision", msg.Remove.GetRevision(), "deployment", msg.Remove.GetDeploymentId())
		a.rec.Remove(msg.Remove)
	case *modelboxv1.DashboardMessage_SetLimits:
		a.log.Info("limits updated", "limits", msg.SetLimits.GetLimits().String())
		a.rec.SetLimits(msg.SetLimits.GetLimits())
	case *modelboxv1.DashboardMessage_RenewResponse:
		a.handleRenewResponse(msg.RenewResponse)
	case *modelboxv1.DashboardMessage_Ping:
		return &modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Pong{Pong: &modelboxv1.Pong{Nonce: msg.Ping.GetNonce()}}}, nil
	default:
		a.log.Warn("ignoring unknown dashboard message", "type", fmt.Sprintf("%T", m.GetMsg()))
	}
	return nil, nil
}

func (a *Agent) probeDrivers(ctx context.Context) []*modelboxv1.DriverInfo {
	type res struct {
		name string
		info *modelboxv1.DriverInfo
	}
	ch := make(chan res, len(a.drivers))
	for name, d := range a.drivers {
		go func() {
			pctx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			info, err := d.Probe(pctx)
			if err != nil {
				info = drivers.DriverInfo{Name: name, Message: err.Error()}
			}
			if info.Name == "" {
				info.Name = name
			}
			ch <- res{name, info.Proto()}
		}()
	}
	out := make([]*modelboxv1.DriverInfo, 0, len(a.drivers))
	for range a.drivers {
		out = append(out, (<-ch).info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetName() < out[j].GetName() })
	return out
}

func (a *Agent) buildHello(ctx context.Context) *modelboxv1.Hello {
	statuses, rev := a.rec.Snapshot()
	hostname, _ := os.Hostname()
	return &modelboxv1.Hello{
		AgentVersion: a.version,
		NodeId:       a.nodeCreds().NodeID(),
		AdvertiseUrl: a.advertiseURL,
		Hardware:     a.hw.Detect(ctx),
		Drivers:      a.probeDrivers(ctx),
		Deployments:  statuses,
		LastRevision: rev,
		Ceilings:     a.cfg.Limits.Proto(),
		Hostname:     hostname,
	}
}

func (a *Agent) buildHeartbeat(ctx context.Context) *modelboxv1.Heartbeat {
	hb := &modelboxv1.Heartbeat{
		RamUsedBytes:  a.hw.RAMUsed(),
		DiskFreeBytes: a.hw.DiskFree(),
		Drivers:       a.probeDrivers(ctx),
	}
	managed := a.rec.ManagedModels()
	for name, d := range a.drivers {
		lctx, cancel := context.WithTimeout(ctx, probeTimeout)
		if loaded, err := d.Loaded(lctx); err == nil {
			for _, lm := range loaded {
				hb.LoadedModels = append(hb.LoadedModels, lm.Proto(name))
				hb.VramUsedBytes += lm.VRAMBytes
			}
		}
		if list, err := d.List(lctx); err == nil {
			for _, im := range list {
				if managed[name][im.Model] || managed[name][ollama.NormalizeName(im.Model)] {
					hb.DiskUsedBytes += im.SizeBytes
				}
			}
		}
		cancel()
	}
	return hb
}

// ---------------------------------------------------------------------------
// Certificate renewal
// ---------------------------------------------------------------------------

// checkRenewal sends a RenewRequest when the certificate expires within
// pki.NodeRenewBefore and no renewal is pending.
func (a *Agent) checkRenewal(send func(*modelboxv1.AgentMessage) error) error {
	creds := a.nodeCreds()
	if a.renewKey != nil || !pki.NeedsRenewal(creds.Cert, time.Now()) {
		return nil
	}
	host, err := pki.HostFromURL(a.advertiseURL)
	if err != nil {
		return err
	}
	key, err := pki.NewKey()
	if err != nil {
		return err
	}
	csr, err := pki.CreateCSR(key, []string{host})
	if err != nil {
		return err
	}
	a.renewKey = key
	a.log.Info("requesting certificate renewal", "expires", creds.Cert.NotAfter.Format(time.RFC3339))
	return send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_RenewRequest{RenewRequest: &modelboxv1.RenewRequest{Csr: csr}}})
}

func (a *Agent) handleRenewResponse(r *modelboxv1.RenewResponse) {
	key := a.renewKey
	a.renewKey = nil
	if key == nil {
		a.log.Warn("unexpected renew response")
		return
	}
	if r.GetError() != "" {
		a.log.Error("certificate renewal refused", "err", r.GetError())
		return
	}
	creds := a.nodeCreds()
	if len(r.GetCaCertificate()) > 0 && !pki.FingerprintsEqual(pki.Fingerprint(r.GetCaCertificate()), pki.Fingerprint(creds.CA.Raw)) {
		a.log.Error("renewal returned a different CA; refusing (CA rotation requires re-enrollment)")
		return
	}
	leaf, err := x509.ParseCertificate(r.GetCertificate())
	if err == nil {
		err = verifyNodeCert(leaf, creds.CA, key, creds.NodeID())
	}
	if err != nil {
		a.log.Error("invalid renewed certificate", "err", err)
		return
	}
	next := &pki.NodeCredentials{Key: key, Cert: leaf, CA: creds.CA}
	if err := next.Save(filepath.Join(a.cfg.DataDir, PKIDir)); err != nil {
		a.log.Error("cannot save renewed certificate", "err", err)
		return
	}
	a.credsMu.Lock()
	a.creds = next
	a.credsMu.Unlock()
	a.certStore.Set(next.TLSCertificate())
	a.log.Info("certificate renewed", "expires", leaf.NotAfter.Format(time.RFC3339))
}
