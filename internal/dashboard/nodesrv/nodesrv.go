// Package nodesrv is the dashboard side of the node control plane: the gRPC
// Enrollment and Control services (ARCHITECTURE.md §2, §3).
//
// Each Control.Connect stream is authenticated per RPC from the TLS state
// (pki.NodeIdentityFromState) and the certificate serial is compared with the
// database (revocation). The first agent message must be Hello; core then
// registers the session and enqueues Welcome. One goroutine owns all sends;
// a full send queue resets the stream (the agent reconnects and gets a fresh
// Welcome). The dashboard pings every 30 s and drops streams silent for 60 s.
//
// Revocation is re-checked right after the session is registered (closing the
// race with a concurrent RevokeNode) and then on every ping tick, so a revoked
// node never keeps a live control stream. Agent messages are rate limited per
// stream (token bucket); a node exceeding it is disconnected.
package nodesrv

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/finn-freitag/modelbox/internal/dashboard/auth"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// Server implements modelboxv1.EnrollmentServer and ControlServer.
type Server struct {
	modelboxv1.UnimplementedEnrollmentServer
	modelboxv1.UnimplementedControlServer

	Core *core.Core
	Log  *slog.Logger

	PingInterval time.Duration // default 30s
	Timeout      time.Duration // default 60s
	HelloTimeout time.Duration // default 30s
	QueueSize    int           // default 512
	// MsgRate / MsgBurst bound the agent messages per stream (token bucket,
	// messages per second); exceeding it closes the stream.
	MsgRate  float64 // default 20
	MsgBurst float64 // default 200
	// ConnectPerMinute / ConnectBurst limit Control.Connect per node id
	// (checked from the certificate before any database work).
	ConnectPerMinute int // default 60
	ConnectBurst     int // default 5

	enrollLimit  *auth.Limiter
	connectLimit *auth.Limiter
	nonce        atomic.Uint64
}

// MaxRecvMsgSize caps one agent message (Hello with all deployment
// statuses is the largest).
const MaxRecvMsgSize = 1 << 20

// New returns a server with default timings.
func New(c *core.Core, log *slog.Logger) *Server {
	return &Server{Core: c, Log: log, PingInterval: 30 * time.Second, Timeout: 60 * time.Second,
		HelloTimeout: 30 * time.Second, QueueSize: 512, MsgRate: 20, MsgBurst: 200,
		ConnectPerMinute: 60, ConnectBurst: 5, enrollLimit: auth.NewLimiter(), connectLimit: auth.NewLimiter()}
}

// GRPCServer builds a grpc.Server with TLS creds, size limits and keepalive
// policy, and registers both services.
func (s *Server) GRPCServer(creds credentials.TransportCredentials) *grpc.Server {
	g := grpc.NewServer(
		grpc.Creds(creds),
		grpc.MaxRecvMsgSize(MaxRecvMsgSize),
		grpc.MaxConcurrentStreams(16),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 30 * time.Second, Timeout: 20 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
		grpc.ConnectionTimeout(15*time.Second),
	)
	modelboxv1.RegisterEnrollmentServer(g, s)
	modelboxv1.RegisterControlServer(g, s)
	return g
}

func peerIP(ctx context.Context) string {
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		if h, _, err := net.SplitHostPort(p.Addr.String()); err == nil {
			return h
		}
		return p.Addr.String()
	}
	return ""
}

// Enroll implements Enrollment.Enroll (rate limited per peer IP).
func (s *Server) Enroll(ctx context.Context, req *modelboxv1.EnrollRequest) (*modelboxv1.EnrollResponse, error) {
	ip := peerIP(ctx)
	if ok, _ := s.enrollLimit.Allow("enroll:"+ip, 10, 10); !ok {
		return nil, status.Error(codes.ResourceExhausted, "too many enrollment attempts")
	}
	if len(req.GetCsr()) > 16<<10 || len(req.GetToken()) > 256 {
		return nil, status.Error(codes.InvalidArgument, "request too large")
	}
	return s.Core.Enroll(ctx, req, ip)
}

// identity authenticates the node of a stream.
func (s *Server) identity(ctx context.Context) (pki.NodeIdentity, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return pki.NodeIdentity{}, status.Error(codes.Unauthenticated, "no peer")
	}
	ti, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return pki.NodeIdentity{}, status.Error(codes.Unauthenticated, "TLS required")
	}
	id, err := pki.NodeIdentityFromState(ti.State)
	if err != nil {
		if errors.Is(err, pki.ErrNoClientCert) {
			return id, status.Error(codes.Unauthenticated, "client certificate required")
		}
		return id, status.Error(codes.Unauthenticated, "invalid client certificate")
	}
	// Reconnect loops cost DB work and SSE fan-out: limit them per node
	// before touching the database (L6).
	if ok, wait := s.connectLimit.Allow("connect:"+id.NodeID, s.ConnectPerMinute, s.ConnectBurst); !ok {
		return id, status.Errorf(codes.ResourceExhausted, "too many reconnects; retry in %s", wait.Round(time.Second)+time.Second)
	}
	if err := s.Core.AuthenticateNode(ctx, id); err != nil {
		return id, err
	}
	return id, nil
}

// session is one Control stream (implements core.NodeSession).
type session struct {
	out       chan *modelboxv1.DashboardMessage
	done      chan struct{}
	closeOnce sync.Once
	overflow  atomic.Bool
}

func (ss *session) Send(m *modelboxv1.DashboardMessage) bool {
	select {
	case <-ss.done:
		return false
	default:
	}
	select {
	case ss.out <- m:
		return true
	default:
		ss.overflow.Store(true)
		ss.Close()
		return false
	}
}

func (ss *session) Close() { ss.closeOnce.Do(func() { close(ss.done) }) }

// Connect implements Control.Connect.
func (s *Server) Connect(stream modelboxv1.Control_ConnectServer) error {
	ctx := stream.Context()
	id, err := s.identity(ctx)
	if err != nil {
		s.Log.Warn("control stream rejected", "peer", peerIP(ctx), "err", err)
		return err
	}
	log := s.Log.With("node", id.NodeID)

	recv := make(chan *modelboxv1.AgentMessage, 16)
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
			case <-ctx.Done():
				return
			}
		}
	}()

	// First message must be Hello.
	var hello *modelboxv1.Hello
	select {
	case m := <-recv:
		hello = m.GetHello()
		if hello == nil {
			return status.Error(codes.FailedPrecondition, "first message must be Hello")
		}
	case err := <-recvErr:
		return err
	case <-time.After(s.HelloTimeout):
		return status.Error(codes.DeadlineExceeded, "no Hello received")
	case <-ctx.Done():
		return ctx.Err()
	}

	sess := &session{out: make(chan *modelboxv1.DashboardMessage, s.QueueSize), done: make(chan struct{})}
	if err := s.Core.NodeConnected(ctx, id.NodeID, hello, sess); err != nil {
		log.Warn("hello rejected", "err", err)
		if _, ok := status.FromError(err); ok {
			return err
		}
		return status.Error(codes.Internal, "internal error")
	}
	defer s.Core.NodeDisconnected(id.NodeID, sess)
	// A RevokeNode between identity() and the registration above found no
	// session to close: check again now that the session is visible.
	if err := s.Core.AuthenticateNode(ctx, id); err != nil {
		log.Warn("node revoked while connecting", "err", err)
		return err
	}

	ping := time.NewTicker(s.PingInterval)
	defer ping.Stop()
	lastSeen := time.Now()
	bucket := tokenBucket{rate: s.MsgRate, burst: s.MsgBurst, tokens: s.MsgBurst, last: time.Now()}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-sess.done:
			if sess.overflow.Load() {
				return status.Error(codes.ResourceExhausted, "send queue overflow; reconnect for a fresh Welcome")
			}
			return status.Error(codes.Aborted, "session closed by dashboard")
		case err := <-recvErr:
			if errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled {
				return nil
			}
			return nil
		case m := <-sess.out:
			if err := stream.Send(m); err != nil {
				return err
			}
		case <-ping.C:
			if err := s.Core.AuthenticateNode(ctx, id); err != nil {
				log.Warn("node certificate no longer accepted, closing stream", "err", err)
				return err
			}
			if time.Since(lastSeen) > s.Timeout {
				log.Warn("node silent, closing stream", "silence", time.Since(lastSeen).Round(time.Second))
				return status.Error(codes.DeadlineExceeded, "no messages received")
			}
			if err := stream.Send(&modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Ping{Ping: &modelboxv1.Ping{Nonce: s.nonce.Add(1)}}}); err != nil {
				return err
			}
		case m := <-recv:
			lastSeen = time.Now()
			if !bucket.take(lastSeen) {
				log.Warn("node exceeds the control message rate, closing stream", "rate", s.MsgRate, "burst", s.MsgBurst)
				return status.Error(codes.ResourceExhausted, "too many control messages")
			}
			s.handle(ctx, id.NodeID, m, sess, log)
		}
	}
}

// tokenBucket is a single-goroutine token bucket (one per stream).
type tokenBucket struct {
	rate, burst, tokens float64
	last                time.Time
}

func (b *tokenBucket) take(now time.Time) bool {
	if b.rate <= 0 {
		return true
	}
	b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (s *Server) handle(ctx context.Context, nodeID string, m *modelboxv1.AgentMessage, sess *session, log *slog.Logger) {
	switch msg := m.GetMsg().(type) {
	case *modelboxv1.AgentMessage_DeploymentStatus:
		s.Core.DeploymentStatus(ctx, nodeID, msg.DeploymentStatus)
	case *modelboxv1.AgentMessage_Heartbeat:
		s.Core.Heartbeat(ctx, nodeID, msg.Heartbeat)
	case *modelboxv1.AgentMessage_RenewRequest:
		resp := s.Core.Renew(ctx, nodeID, msg.RenewRequest.GetCsr())
		if resp.GetError() != "" {
			log.Warn("certificate renewal refused", "err", resp.GetError())
		} else {
			log.Info("node certificate renewed")
		}
		sess.Send(&modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_RenewResponse{RenewResponse: resp}})
	case *modelboxv1.AgentMessage_Pong:
		s.Core.Touch(ctx, nodeID)
	case *modelboxv1.AgentMessage_Hello:
		log.Warn("duplicate Hello ignored")
	default:
		log.Debug("unknown agent message ignored")
	}
}
