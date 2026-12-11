//go:build integration

package integration

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// rawStream opens a control stream for a and sends hello (node id and
// advertise URL are filled in when empty). Messages arrive on the returned
// channel (Pings are answered); it is closed with the stream error.
func rawStream(t *testing.T, e *env, a *agent, hello *modelboxv1.Hello) (modelboxv1.Control_ConnectClient, <-chan *modelboxv1.DashboardMessage, <-chan error) {
	t.Helper()
	conn := grpcConn(t, e.grpcAddr, credentials.NewTLS(pki.ControlClientTLS(a.creds.CA, pki.NewCertStore(a.creds.TLSCertificate()))))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stream, err := modelboxv1.NewControlClient(conn).Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if hello.NodeId == "" {
		hello.NodeId = a.nodeID
	}
	if hello.AdvertiseUrl == "" {
		hello.AdvertiseUrl = "https://" + a.addr
	}
	if err := stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Hello{Hello: hello}}); err != nil {
		t.Fatal(err)
	}
	msgs := make(chan *modelboxv1.DashboardMessage, 64)
	errc := make(chan error, 1)
	go func() {
		defer close(msgs)
		for {
			m, err := stream.Recv()
			if err != nil {
				errc <- err
				return
			}
			if p := m.GetPing(); p != nil {
				_ = stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Pong{Pong: &modelboxv1.Pong{Nonce: p.Nonce}}})
				continue
			}
			msgs <- m
		}
	}()
	return stream, msgs, errc
}

func waitMsg(t *testing.T, msgs <-chan *modelboxv1.DashboardMessage, d time.Duration) *modelboxv1.DashboardMessage {
	t.Helper()
	select {
	case m, ok := <-msgs:
		if !ok {
			return nil
		}
		return m
	case <-time.After(d):
		t.Fatalf("no dashboard message within %s", d)
	}
	return nil
}

func waitClosed(t *testing.T, msgs <-chan *modelboxv1.DashboardMessage, errc <-chan error, d time.Duration) error {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case _, ok := <-msgs:
			if !ok {
				return <-errc
			}
		case <-deadline:
			t.Fatalf("stream still open after %s", d)
		}
	}
}

// M1 (regression for the auditor's TestPoCHelloRevisionLoop): an absurd
// Hello.last_revision must not make the dashboard loop on revision bumps; the
// Welcome arrives at once with a plausible revision.
func TestHelloRevisionBounded(t *testing.T) {
	e := newEnv(t)
	a := newAgent(t, e, e.enrollToken())
	for _, lr := range []uint64{1 << 40, math.MaxInt64, math.MaxUint64, core.MaxRevisionSkew + 10} {
		before, _ := e.store.Q().GetNode(context.Background(), a.nodeID)
		start := time.Now()
		_, msgs, _ := rawStream(t, e, a, &modelboxv1.Hello{LastRevision: lr})
		w := waitMsg(t, msgs, 2*time.Second).GetWelcome()
		if w == nil {
			t.Fatalf("last_revision %d: first message is not a Welcome", lr)
		}
		if time.Since(start) > time.Second {
			t.Fatalf("last_revision %d: Welcome took %s", lr, time.Since(start))
		}
		after, _ := e.store.Q().GetNode(context.Background(), a.nodeID)
		if after.Revision != before.Revision || w.GetRevision() != uint64(before.Revision) {
			t.Fatalf("last_revision %d: revision %d -> %d (welcome %d), want unchanged", lr, before.Revision, after.Revision, w.GetRevision())
		}
	}
	// A plausible value ahead of the dashboard (restored DB) is followed in
	// one step.
	before, _ := e.store.Q().GetNode(context.Background(), a.nodeID)
	_, msgs, _ := rawStream(t, e, a, &modelboxv1.Hello{LastRevision: uint64(before.Revision) + 500})
	w := waitMsg(t, msgs, 2*time.Second).GetWelcome()
	if want := uint64(before.Revision) + 501; w.GetRevision() != want {
		t.Fatalf("welcome revision %d, want %d", w.GetRevision(), want)
	}
}

// L5/M1: a revocation closes a live stream, also when it bypasses
// Core.RevokeNode's disconnect (periodic re-check on the ping tick).
func TestRevokedNodeLosesStream(t *testing.T) {
	e := newEnv(t)
	a := newAgent(t, e, e.enrollToken())
	_, msgs, errc := rawStream(t, e, a, &modelboxv1.Hello{})
	if waitMsg(t, msgs, 2*time.Second).GetWelcome() == nil {
		t.Fatal("no welcome")
	}
	eventually(t, "online", func() bool { return e.core.Online(a.nodeID) })
	// Revoke in the database only: no session close from core.
	if err := e.store.Q().RevokeNode(context.Background(), a.nodeID); err != nil {
		t.Fatal(err)
	}
	err := waitClosed(t, msgs, errc, 3*time.Second)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("stream ended with %v, want PermissionDenied", err)
	}
	eventually(t, "offline", func() bool { return !e.core.Online(a.nodeID) })

	// Revoked before Hello: rejected at connect.
	_, msgs, errc = rawStream(t, e, a, &modelboxv1.Hello{})
	if err := waitClosed(t, msgs, errc, 3*time.Second); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("revoked connect: %v", err)
	}
}

// L7: Hello may not change the enrolled advertise_url, and it is validated
// as strictly as at enrollment.
func TestHelloAdvertiseURL(t *testing.T) {
	e := newEnv(t)
	a := newAgent(t, e, e.enrollToken())
	for adv, want := range map[string]codes.Code{
		"https://evil.example:7444":           codes.FailedPrecondition,
		"https://" + a.addr + "/x":            codes.InvalidArgument,
		"https://user@" + a.addr:              codes.InvalidArgument,
		"https://" + a.addr + "?q=1":          codes.InvalidArgument,
		"http://" + a.addr:                    codes.InvalidArgument,
		"https://" + a.addr + "#frag":         codes.InvalidArgument,
		"https://" + strings.Repeat("a", 400): codes.InvalidArgument,
	} {
		_, msgs, errc := rawStream(t, e, a, &modelboxv1.Hello{AdvertiseUrl: adv})
		if err := waitClosed(t, msgs, errc, 3*time.Second); status.Code(err) != want {
			t.Errorf("%s: %v, want %s", adv, err, want)
		}
	}
	n, _ := e.store.Q().GetNode(context.Background(), a.nodeID)
	if n.AdvertiseURL != "https://"+a.addr {
		t.Fatalf("advertise_url changed to %q", n.AdvertiseURL)
	}
	// Same URL with a trailing slash is fine.
	_, msgs, _ := rawStream(t, e, a, &modelboxv1.Hello{AdvertiseUrl: "https://" + a.addr + "/"})
	if waitMsg(t, msgs, 2*time.Second).GetWelcome() == nil {
		t.Fatal("no welcome for the enrolled URL with trailing slash")
	}
}

// L6: node-reported values are bounded, and a message flood drops the stream.
func TestNodeReportBoundsAndRate(t *testing.T) {
	e := newEnv(t)
	a := newAgent(t, e, e.enrollToken())
	var gpus []*modelboxv1.GPU
	for i := 0; i < 500; i++ {
		gpus = append(gpus, &modelboxv1.GPU{Vendor: "nvidia", Name: strings.Repeat("g", 500), VramBytes: math.MaxInt64})
	}
	stream, msgs, errc := rawStream(t, e, a, &modelboxv1.Hello{Hardware: &modelboxv1.Hardware{CpuCores: -5, RamBytes: -1, Gpus: gpus, DiskTotalBytes: math.MaxInt64}})
	if waitMsg(t, msgs, 2*time.Second).GetWelcome() == nil {
		t.Fatal("no welcome")
	}
	n, _ := e.store.Q().GetNode(context.Background(), a.nodeID)
	hw := n.Hardware
	if len(hw.GPUs) != core.MaxGPUs || hw.CPUCores != 0 || hw.RAMBytes != 0 || hw.DiskTotalBytes != core.MaxReportedBytes ||
		len(hw.GPUs[0].Name) > 100 || hw.VRAMBytes() <= 0 || hw.VRAMBytes() > core.MaxGPUs*core.MaxReportedBytes {
		t.Fatalf("hardware not bounded: gpus=%d cores=%d ram=%d disk=%d vram=%d", len(hw.GPUs), hw.CPUCores, hw.RAMBytes, hw.DiskTotalBytes, hw.VRAMBytes())
	}
	// Flood with heartbeats beyond burst (200) + rate.
	go func() {
		for i := 0; i < 2000; i++ {
			if stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Heartbeat{Heartbeat: &modelboxv1.Heartbeat{}}}) != nil {
				return
			}
		}
	}()
	if err := waitClosed(t, msgs, errc, 10*time.Second); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("flood: stream ended with %v, want ResourceExhausted", err)
	}
}

// L7: renewal is refused for certificates that are not close to expiry.
func TestRenewOnlyWhenDue(t *testing.T) {
	e := newEnv(t)
	a := newAgent(t, e, e.enrollToken())
	stream, msgs, _ := rawStream(t, e, a, &modelboxv1.Hello{})
	if waitMsg(t, msgs, 2*time.Second).GetWelcome() == nil {
		t.Fatal("no welcome")
	}
	key, _ := pki.NewKey()
	csr, _ := pki.CreateCSR(key, []string{"127.0.0.1"})
	if err := stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_RenewRequest{RenewRequest: &modelboxv1.RenewRequest{Csr: csr}}}); err != nil {
		t.Fatal(err)
	}
	for {
		m := waitMsg(t, msgs, 3*time.Second)
		if r := m.GetRenewResponse(); r != nil {
			if r.GetError() == "" || len(r.GetCertificate()) != 0 {
				t.Fatalf("renewal of a fresh certificate was granted: %+v", r)
			}
			break
		}
	}
	n, _ := e.store.Q().GetNode(context.Background(), a.nodeID)
	if n.RenewedAt != nil {
		t.Fatal("renewed_at set")
	}
}

// L6: reconnect loops of one node are rate limited before any DB work.
func TestConnectRateLimit(t *testing.T) {
	e := newEnv(t)
	a := newAgent(t, e, e.enrollToken())
	e.ns.ConnectPerMinute, e.ns.ConnectBurst = 6, 3
	got := map[codes.Code]int{}
	for i := 0; i < 6; i++ {
		_, msgs, errc := rawStream(t, e, a, &modelboxv1.Hello{})
		if m := waitMsgOrClose(msgs, 2*time.Second); m != nil && m.GetWelcome() != nil {
			got[codes.OK]++
			continue
		}
		got[status.Code(<-errc)]++
	}
	if got[codes.OK] != 3 || got[codes.ResourceExhausted] != 3 {
		t.Fatalf("connect results %v, want 3 OK and 3 ResourceExhausted", got)
	}
}

func waitMsgOrClose(msgs <-chan *modelboxv1.DashboardMessage, d time.Duration) *modelboxv1.DashboardMessage {
	select {
	case m := <-msgs:
		return m
	case <-time.After(d):
		return nil
	}
}
