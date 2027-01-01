package core

import (
	"context"
	"errors"
	"math"
	"net/url"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/events"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// ---------------------------------------------------------------- enrollment tokens

// EnrollTokenInput is a token creation request.
type EnrollTokenInput struct {
	Name             string `json:"name"`
	ExpiresInSeconds int64  `json:"expires_in_seconds"`
	NodeID           string `json:"node_id"`
}

// CreateEnrollToken creates a single-use token and returns it once.
func (c *Core) CreateEnrollToken(ctx context.Context, a Actor, in EnrollTokenInput) (*store.EnrollToken, string, error) {
	if !a.P.Can(authz.PermNodesManage) {
		return nil, "", forbidden()
	}
	if a.P.ViaKey() {
		// A leaked manage key must not be able to enroll (or re-enroll) a
		// rogue node that then receives deployments and prompts.
		return nil, "", sessionRequired("creating enrollment tokens")
	}
	ttl := in.ExpiresInSeconds
	if ttl == 0 {
		ttl = 86400
	}
	if ttl < 300 || ttl > 30*86400 {
		return nil, "", apierr.New(apierr.Validation, "expires_in_seconds must be between 300 and 2592000")
	}
	t := &store.EnrollToken{ID: store.NewID(), Name: trimLen(in.Name, 100), ExpiresAt: c.now().Add(time.Duration(ttl) * time.Second)}
	if in.NodeID != "" {
		if !store.ValidID(in.NodeID) {
			return nil, "", apierr.New(apierr.Validation, "invalid node_id")
		}
		if _, err := c.Store.Q().GetNode(ctx, in.NodeID); err != nil {
			return nil, "", err
		}
		t.NodeID = &in.NodeID
	}
	uid := a.P.UserID
	t.CreatedBy = &uid
	tok, err := pki.NewEnrollToken(c.CA.Fingerprint())
	if err != nil {
		return nil, "", err
	}
	if err := c.Store.Q().CreateEnrollToken(ctx, t, tok.Hash()); err != nil {
		return nil, "", err
	}
	c.Audit(ctx, a, "enroll_token.create", "enroll_token", t.ID, map[string]any{"name": t.Name, "node_id": in.NodeID})
	return t, tok.String(), nil
}

// ListEnrollTokens lists tokens (admin).
func (c *Core) ListEnrollTokens(ctx context.Context, a Actor) ([]*store.EnrollToken, error) {
	if !a.P.Can(authz.PermNodesManage) {
		return nil, forbidden()
	}
	return c.Store.Q().ListEnrollTokens(ctx)
}

// DeleteEnrollToken deletes a token (admin).
func (c *Core) DeleteEnrollToken(ctx context.Context, a Actor, id string) error {
	if !a.P.Can(authz.PermNodesManage) {
		return forbidden()
	}
	if err := c.Store.Q().DeleteEnrollToken(ctx, id); err != nil {
		return err
	}
	c.Audit(ctx, a, "enroll_token.delete", "enroll_token", id, nil)
	return nil
}

// ---------------------------------------------------------------- enrollment (gRPC)

// Enroll handles Enrollment.Enroll. The token is consumed atomically in the
// same transaction that creates (or re-certifies) the node, so concurrent
// enrollments with one token yield exactly one certificate and a failed
// signing does not burn the token. Errors are gRPC status errors.
func (c *Core) Enroll(ctx context.Context, req *modelboxv1.EnrollRequest, peerIP string) (*modelboxv1.EnrollResponse, error) {
	tok, err := pki.ParseEnrollToken(req.GetToken())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "malformed enrollment token")
	}
	if !pki.FingerprintsEqual(tok.CAFingerprint, c.CA.Fingerprint()) {
		return nil, status.Error(codes.PermissionDenied, "enrollment token belongs to another dashboard")
	}
	adv, host, err := validateAdvertiseURL(req.GetAdvertiseUrl())
	if err != nil {
		return nil, err
	}
	hostname := trimLen(req.GetHostname(), 100)
	newID := store.NewID()
	var nodeID string
	var cert []byte
	reenroll := false
	err = c.Store.Tx(ctx, func(q *store.Q) error {
		t, err := q.ConsumeEnrollToken(ctx, tok.Hash(), newID)
		if err != nil {
			if errors.Is(err, apierr.ErrNotFound) {
				return status.Error(codes.PermissionDenied, "enrollment token is invalid, expired or already used")
			}
			return err
		}
		nodeID = newID
		if t.NodeID != nil {
			nodeID, reenroll = *t.NodeID, true
		}
		crt, err := c.CA.SignNodeCSR(req.GetCsr(), nodeID, []string{host})
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "invalid CSR: %v", err)
		}
		serial := pki.SerialString(crt.SerialNumber)
		na := crt.NotAfter
		cert = crt.Raw
		if reenroll {
			return q.SetNodeCert(ctx, nodeID, serial, na, false, adv)
		}
		name := hostname
		if name == "" {
			name = "node-" + nodeID[:8]
		}
		return q.CreateNode(ctx, &store.Node{ID: nodeID, Name: name, Hostname: hostname, AdvertiseURL: adv,
			AgentVersion: trimLen(req.GetAgentVersion(), 64), CertSerial: &serial, CertNotAfter: &na})
	})
	if err != nil {
		if _, ok := status.FromError(err); ok {
			c.Log.Warn("enrollment rejected", "peer", peerIP, "err", err)
			c.Audit(ctx, Actor{IP: peerIP}, "node.enroll_failed", "node", "", map[string]any{"reason": status.Convert(err).Message()})
			return nil, err
		}
		c.Log.Error("enrollment failed", "err", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if reenroll {
		c.disconnect(nodeID)
		c.nodeChanged(nodeID)
	}
	c.Audit(ctx, Actor{IP: peerIP}, "node.enroll", "node", nodeID, map[string]any{"advertise_url": adv, "hostname": hostname, "reenroll": reenroll})
	c.publishNode(ctx, nodeID)
	return &modelboxv1.EnrollResponse{NodeId: nodeID, Certificate: cert, CaCertificate: c.CA.Cert.Raw}, nil
}

// validateAdvertiseURL checks a node's advertise_url (enrollment and Hello
// use the same rules): https://host[:port], no credentials, path, query or
// fragment. It returns the trimmed URL and its host.
func validateAdvertiseURL(raw string) (adv, host string, err error) {
	adv = strings.TrimSpace(raw)
	u, perr := url.Parse(adv)
	if perr != nil || len(adv) > 300 || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", "", status.Error(codes.InvalidArgument, "advertise_url must be https://host:port")
	}
	host, herr := pki.HostFromURL(adv)
	if herr != nil {
		return "", "", status.Error(codes.InvalidArgument, "advertise_url: invalid host")
	}
	return adv, host, nil
}

// sameAdvertiseURL compares two advertise URLs ignoring a trailing slash and
// the case of scheme and host.
func sameAdvertiseURL(a, b string) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "/")) }
	return norm(a) == norm(b)
}

// rejectAdvertiseChange logs (and audits once per distinct value) a Hello
// that tried to change the enrolled advertise_url.
func (c *Core) rejectAdvertiseChange(ctx context.Context, nodeID, enrolled, got string) {
	c.Log.Warn("node tried to change its advertise_url; re-enrollment required", "node", nodeID, "enrolled", enrolled, "hello", got)
	c.advMu.Lock()
	seen := c.advRejected[nodeID] == got
	c.advRejected[nodeID] = got
	c.advMu.Unlock()
	if !seen {
		c.Audit(ctx, Actor{}, "node.advertise_url_rejected", "node", nodeID, map[string]any{"enrolled": enrolled, "hello": trimLen(got, 300)})
	}
}

// AuthenticateNode checks a presented node certificate against the stored
// serial (revocation). Errors are gRPC status errors.
func (c *Core) AuthenticateNode(ctx context.Context, id pki.NodeIdentity) error {
	n, err := c.Store.Q().GetNode(ctx, id.NodeID)
	if err != nil {
		return status.Error(codes.PermissionDenied, "unknown node")
	}
	if !n.SerialAccepted(id.Serial, c.now(), RenewalGrace) {
		return status.Error(codes.PermissionDenied, "node certificate revoked")
	}
	return nil
}

// ---------------------------------------------------------------- control stream

func limitsFromProto(l *modelboxv1.Limits) store.Limits {
	return store.Limits{MaxRAMBytes: clampBytes(l.GetMaxRamBytes()), MaxVRAMBytes: clampBytes(l.GetMaxVramBytes()), MaxDiskBytes: clampBytes(l.GetMaxDiskBytes()),
		MaxLoadedModels: clampInt32(l.GetMaxLoadedModels(), 1024), NumParallel: clampInt32(l.GetNumParallel(), 1024), CPUThreads: clampInt32(l.GetCpuThreads(), maxCPUCores)}
}

// Bounds for values reported by nodes (L6): a node must not be able to store
// unbounded data or values that overflow sums (VRAM, reservations).
const (
	// MaxGPUs is the number of GPUs stored per node.
	MaxGPUs = 16
	// MaxReportedBytes caps every byte count a node reports (1 PiB).
	MaxReportedBytes = int64(1) << 50
	maxCPUCores      = 4096
	// MaxRevisionSkew is how far a node's Hello.last_revision may be ahead of
	// the stored revision before it is treated as implausible.
	MaxRevisionSkew = 1_000_000
)

func clampBytes(v int64) int64 { return min(max(v, 0), MaxReportedBytes) }

func clampInt32(v, hi int32) int32 { return min(max(v, 0), hi) }

func hardwareFromProto(hw *modelboxv1.Hardware) store.Hardware {
	out := store.Hardware{CPUCores: clampInt32(hw.GetCpuCores(), maxCPUCores), RAMBytes: clampBytes(hw.GetRamBytes()),
		DiskFreeBytes: clampBytes(hw.GetDiskFreeBytes()), DiskTotalBytes: clampBytes(hw.GetDiskTotalBytes()),
		OS: trimLen(hw.GetOs(), 32), Arch: trimLen(hw.GetArch(), 32), GPUs: []store.GPU{}}
	for _, g := range hw.GetGpus() {
		if len(out.GPUs) >= MaxGPUs {
			break
		}
		out.GPUs = append(out.GPUs, store.GPU{Vendor: trimLen(g.GetVendor(), 32), Name: trimLen(g.GetName(), 100), VRAMBytes: clampBytes(g.GetVramBytes())})
	}
	return out
}

func limitsToProto(l store.Limits) *modelboxv1.Limits {
	return &modelboxv1.Limits{MaxRamBytes: l.MaxRAMBytes, MaxVramBytes: l.MaxVRAMBytes, MaxDiskBytes: l.MaxDiskBytes,
		MaxLoadedModels: l.MaxLoadedModels, NumParallel: l.NumParallel, CpuThreads: l.CPUThreads}
}

func driversFromProto(ds []*modelboxv1.DriverInfo) []store.DriverInfo {
	out := []store.DriverInfo{}
	for _, d := range ds {
		if len(out) >= 16 {
			break
		}
		caps := d.GetCapabilities()
		if len(caps) > 16 {
			caps = caps[:16]
		}
		out = append(out, store.DriverInfo{Name: trimLen(d.GetName(), 32), Version: trimLen(d.GetVersion(), 64), Healthy: d.GetHealthy(),
			Message: trimLen(d.GetMessage(), 500), Capabilities: caps})
	}
	return out
}

// PhaseName maps a proto phase to the stored name.
func PhaseName(p modelboxv1.DeploymentPhase) string {
	switch p {
	case modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_PULLING:
		return store.PhasePulling
	case modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_READY:
		return store.PhaseReady
	case modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_FAILED:
		return store.PhaseFailed
	case modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVING, modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVED:
		return store.PhaseRemoving
	}
	return store.PhasePending
}

// NodeConnected handles Hello: stores node facts, reconciles reported
// deployments, registers sess (replacing and closing an older session) and
// enqueues Welcome as the first message – all under the node lock.
func (c *Core) NodeConnected(ctx context.Context, nodeID string, h *modelboxv1.Hello, sess NodeSession) error {
	if h.GetNodeId() != nodeID {
		return status.Error(codes.PermissionDenied, "hello.node_id does not match the client certificate")
	}
	adv := strings.TrimSpace(h.GetAdvertiseUrl())
	if adv != "" {
		var err error
		if adv, _, err = validateAdvertiseURL(adv); err != nil {
			return err
		}
	}
	lock := c.nodeLock(nodeID)
	lock.Lock()
	defer lock.Unlock()

	q := c.Store.Q()
	n, err := q.GetNode(ctx, nodeID)
	if err != nil {
		return status.Error(codes.PermissionDenied, "unknown node")
	}
	if adv != "" && !sameAdvertiseURL(adv, n.AdvertiseURL) {
		// The inference address is fixed at enrollment: a node (or a stolen
		// node certificate) must not redirect the dashboard's inference
		// traffic or obtain renewed certificates for other names. Changing
		// it requires re-enrollment with a token bound to this node.
		c.rejectAdvertiseChange(ctx, nodeID, n.AdvertiseURL, adv)
		return status.Errorf(codes.FailedPrecondition, "advertise_url %q differs from the enrolled %q; re-enroll this node with an enrollment token bound to its node_id to change it", adv, n.AdvertiseURL)
	}
	n.Hardware = hardwareFromProto(h.GetHardware())
	n.Drivers = driversFromProto(h.GetDrivers())
	n.Ceilings = limitsFromProto(h.GetCeilings())
	if hn := trimLen(h.GetHostname(), 100); hn != "" {
		n.Hostname = hn
	}
	n.AgentVersion = trimLen(h.GetAgentVersion(), 64)
	if err := q.UpdateNodeHello(ctx, n); err != nil {
		return err
	}

	deps, err := q.ListNodeDeployments(ctx, nodeID)
	if err != nil {
		return err
	}
	reported := map[string]*modelboxv1.DeploymentStatus{}
	for _, st := range h.GetDeployments() {
		reported[st.GetDeploymentId()] = st
	}
	var desired []*modelboxv1.Deployment
	for _, d := range deps {
		st := reported[d.ID]
		r := d.Replica(nodeID)
		if r == nil {
			continue
		}
		if r.Deleting {
			if st == nil || st.GetPhase() == modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVED {
				c.replicaRemoved(ctx, d, nodeID)
			}
			continue
		}
		if st != nil {
			_, _ = q.UpdateReplicaStatus(ctx, nodeID, d.ID, PhaseName(st.GetPhase()), st.GetProgressBytes(), st.GetTotalBytes(), st.GetMessage(), int64(st.GetRevision()))
		}
		desired = append(desired, c.deploymentProto(d, n, r.Revision))
	}
	rev := n.Revision
	if lr := h.GetLastRevision(); lr > uint64(max(rev, 0)) {
		if lr > math.MaxInt64 || lr-uint64(max(rev, 0)) > MaxRevisionSkew {
			// Absurd value (a buggy or malicious agent): do not follow it. The
			// Welcome below is authoritative, the agent resets its revision.
			c.Log.Warn("ignoring implausible last_revision from node", "node", nodeID, "last_revision", lr, "revision", rev)
		} else {
			// The agent has seen a newer revision than we know (e.g. DB
			// restored): move ahead in one statement so our messages are not
			// ignored.
			if rev, err = q.AdvanceNodeRevision(ctx, nodeID, int64(lr)); err != nil {
				return err
			}
		}
	}

	c.sessMu.Lock()
	old := c.sessions[nodeID]
	c.sessions[nodeID] = sess
	c.sessMu.Unlock()
	if old != nil {
		old.Close()
	}
	sess.Send(&modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Welcome{Welcome: &modelboxv1.Welcome{
		NodeId: nodeID, Revision: uint64(rev), Limits: limitsToProto(n.Limits), Deployments: desired}}})
	c.Log.Info("node connected", "node", nodeID, "name", n.Name, "revision", rev, "deployments", len(desired))
	c.publishNode(ctx, nodeID)
	c.publishNodeDeployments(ctx, nodeID)
	return nil
}

// NodeDisconnected unregisters sess (if it is still the current session).
func (c *Core) NodeDisconnected(nodeID string, sess NodeSession) {
	c.sessMu.Lock()
	cur := c.sessions[nodeID] == sess
	if cur {
		delete(c.sessions, nodeID)
	}
	c.sessMu.Unlock()
	if cur {
		c.Log.Info("node disconnected", "node", nodeID)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Store.Q().TouchNode(ctx, nodeID)
		c.publishNode(ctx, nodeID)
		c.publishNodeDeployments(ctx, nodeID)
	}
}

// DeploymentStatus handles a status report.
func (c *Core) DeploymentStatus(ctx context.Context, nodeID string, st *modelboxv1.DeploymentStatus) {
	id := st.GetDeploymentId()
	if !store.ValidID(id) {
		return
	}
	q := c.Store.Q()
	if st.GetPhase() == modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVED {
		lock := c.nodeLock(nodeID)
		lock.Lock()
		defer lock.Unlock()
		d, err := q.GetDeployment(ctx, id)
		if err != nil {
			return
		}
		r := d.Replica(nodeID)
		if r == nil {
			return
		}
		if r.Deleting {
			c.replicaRemoved(ctx, d, nodeID)
			return
		}
		// The agent dropped a deployment we still want (e.g. it processed an
		// out-of-date Remove): re-apply it with a fresh revision.
		err = c.Store.Tx(ctx, func(tq *store.Q) error {
			rev, err := tq.BumpNodeRevision(ctx, nodeID)
			if err != nil {
				return err
			}
			r.Revision = rev
			return tq.PutReplica(ctx, d.ID, *r)
		})
		if err == nil {
			c.sendApply(ctx, d, *r)
		}
		return
	}
	ok, err := q.UpdateReplicaStatus(ctx, nodeID, id, PhaseName(st.GetPhase()), st.GetProgressBytes(), st.GetTotalBytes(), st.GetMessage(), int64(st.GetRevision()))
	if err != nil {
		c.Log.Warn("store deployment status", "deployment", id, "err", err)
		return
	}
	if !ok {
		// Unknown deployment: tell the agent to drop it.
		lock := c.nodeLock(nodeID)
		lock.Lock()
		if rev, err := q.BumpNodeRevision(ctx, nodeID); err == nil {
			c.sendRemove(nodeID, id, rev)
		}
		lock.Unlock()
		return
	}
	if d, err := q.GetDeployment(ctx, id); err == nil {
		c.publishDeployment(d)
	}
}

// Heartbeat stores a heartbeat.
func (c *Core) Heartbeat(ctx context.Context, nodeID string, hb *modelboxv1.Heartbeat) {
	now := c.now().UTC()
	u := store.NodeUsage{RAMUsedBytes: clampBytes(hb.GetRamUsedBytes()), VRAMUsedBytes: clampBytes(hb.GetVramUsedBytes()),
		DiskUsedBytes: clampBytes(hb.GetDiskUsedBytes()), DiskFreeBytes: clampBytes(hb.GetDiskFreeBytes()), UpdatedAt: &now}
	loaded := []store.LoadedModel{}
	for _, m := range hb.GetLoadedModels() {
		if len(loaded) >= 64 {
			break
		}
		lm := store.LoadedModel{Driver: trimLen(m.GetDriver(), 32), Model: trimLen(m.GetModel(), 200), SizeBytes: clampBytes(m.GetSizeBytes()), VRAMBytes: clampBytes(m.GetVramBytes())}
		if m.GetExpiresAt() != nil {
			t := m.GetExpiresAt().AsTime()
			lm.ExpiresAt = &t
		}
		loaded = append(loaded, lm)
	}
	var drivers []store.DriverInfo
	if len(hb.GetDrivers()) > 0 {
		drivers = driversFromProto(hb.GetDrivers())
	}
	if err := c.Store.Q().UpdateNodeHeartbeat(ctx, nodeID, u, loaded, drivers); err != nil {
		c.Log.Warn("store heartbeat", "node", nodeID, "err", err)
		return
	}
	c.loadedMu.Lock()
	c.loaded[nodeID] = loadedModels{at: now, models: loaded}
	c.loadedMu.Unlock()
	c.publishNode(ctx, nodeID)
}

type loadedModels struct {
	at     time.Time
	models []store.LoadedModel
}

// LoadedModels returns the models resident on a node according to its last
// heartbeat and when that was received. n may be an older snapshot: requests
// waiting in the queue hold one.
func (c *Core) LoadedModels(n *store.Node) ([]store.LoadedModel, time.Time) {
	c.loadedMu.Lock()
	l, ok := c.loaded[n.ID]
	c.loadedMu.Unlock()
	if ok {
		return l.models, l.at
	}
	if n.Usage.UpdatedAt == nil {
		return nil, time.Time{}
	}
	return n.LoadedModels, *n.Usage.UpdatedAt
}

// Touch records liveness (Pong).
func (c *Core) Touch(ctx context.Context, nodeID string) { _ = c.Store.Q().TouchNode(ctx, nodeID) }

// Renew signs a renewal CSR for a connected node.
func (c *Core) Renew(ctx context.Context, nodeID string, csr []byte) *modelboxv1.RenewResponse {
	n, err := c.Store.Q().GetNode(ctx, nodeID)
	if err != nil || n.Revoked() {
		return &modelboxv1.RenewResponse{Error: "node revoked"}
	}
	now := c.now()
	// Renewal is only for certificates close to expiry, and at most once per
	// RenewInterval: a stolen node certificate must not be usable to mint
	// fresh certificates (and lock out the legitimate node) at will.
	if n.CertNotAfter != nil && n.CertNotAfter.Sub(now) > pki.NodeRenewBefore+24*time.Hour {
		c.Log.Warn("renewal refused: certificate not due", "node", nodeID, "not_after", n.CertNotAfter)
		return &modelboxv1.RenewResponse{Error: "certificate is not due for renewal yet"}
	}
	if n.RenewedAt != nil && now.Sub(*n.RenewedAt) < RenewInterval {
		return &modelboxv1.RenewResponse{Error: "certificate was renewed recently; try again later"}
	}
	host, err := pki.HostFromURL(n.AdvertiseURL)
	if err != nil {
		return &modelboxv1.RenewResponse{Error: "node has no valid advertise_url"}
	}
	crt, err := c.CA.SignNodeCSR(csr, nodeID, []string{host})
	if err != nil {
		return &modelboxv1.RenewResponse{Error: "invalid CSR: " + err.Error()}
	}
	if err := c.Store.Q().SetNodeCert(ctx, nodeID, pki.SerialString(crt.SerialNumber), crt.NotAfter, true, ""); err != nil {
		return &modelboxv1.RenewResponse{Error: "node revoked"}
	}
	c.Audit(ctx, Actor{}, "node.renew", "node", nodeID, map[string]any{"not_after": crt.NotAfter})
	c.nodeChanged(nodeID)
	return &modelboxv1.RenewResponse{Certificate: crt.Raw, CaCertificate: c.CA.Cert.Raw}
}

// ---------------------------------------------------------------- node management

// ListNodes lists nodes (installer read, admin).
func (c *Core) ListNodes(ctx context.Context, a Actor) ([]*store.Node, error) {
	if !a.P.Can(authz.PermNodesRead) {
		return nil, forbidden()
	}
	return c.Store.Q().ListNodes(ctx)
}

// GetNode returns a node (installer read, admin).
func (c *Core) GetNode(ctx context.Context, a Actor, id string) (*store.Node, error) {
	if !a.P.Can(authz.PermNodesRead) {
		return nil, forbidden()
	}
	return c.Store.Q().GetNode(ctx, id)
}

// NodeUpdate is a node patch.
type NodeUpdate struct {
	Name   *string       `json:"name"`
	Limits *store.Limits `json:"limits"`
}

// ValidateLimits checks effective limits against ceilings and hardware.
func ValidateLimits(l, ceil store.Limits, hw store.Hardware) error {
	type chk struct {
		name        string
		v, ceil, hw int64
	}
	for _, x := range []chk{
		{"max_ram_bytes", l.MaxRAMBytes, ceil.MaxRAMBytes, hw.RAMBytes},
		{"max_vram_bytes", l.MaxVRAMBytes, ceil.MaxVRAMBytes, hw.VRAMBytes()},
		{"max_disk_bytes", l.MaxDiskBytes, ceil.MaxDiskBytes, hw.DiskTotalBytes},
		{"max_loaded_models", int64(l.MaxLoadedModels), int64(ceil.MaxLoadedModels), 0},
		{"num_parallel", int64(l.NumParallel), int64(ceil.NumParallel), 0},
		{"cpu_threads", int64(l.CPUThreads), int64(ceil.CPUThreads), int64(hw.CPUCores)},
	} {
		switch {
		case x.v < 0:
			return apierr.New(apierr.Validation, "%s must be >= 0", x.name)
		case x.v > 0 && x.ceil > 0 && x.v > x.ceil:
			return apierr.New(apierr.Validation, "%s exceeds the node ceiling (%d)", x.name, x.ceil)
		case x.v > 0 && x.hw > 0 && x.v > x.hw:
			return apierr.New(apierr.Validation, "%s exceeds the detected hardware (%d)", x.name, x.hw)
		}
	}
	if r := l.RAMOvercommit; r != 0 && (r < 1 || r > MaxRAMOvercommit) {
		return apierr.New(apierr.Validation, "ram_overcommit must be 0 (instance default) or between 1 and %g", float64(MaxRAMOvercommit))
	}
	return nil
}

// MaxRAMOvercommit is the highest allowed RAM overcommit ratio.
const MaxRAMOvercommit = 4

// RAMOvercommit is the effective RAM overcommit ratio of a node: its own
// setting, else the instance default, never below 1.
func (c *Core) RAMOvercommit(n *store.Node) float64 {
	r := n.Limits.RAMOvercommit
	if r == 0 {
		r = c.Settings().DefaultRAMOvercommit
	}
	return max(r, 1)
}

// UpdateNode renames a node or sets limits (admin) and pushes SetLimits.
func (c *Core) UpdateNode(ctx context.Context, a Actor, id string, in NodeUpdate) (*store.Node, error) {
	if !a.P.Can(authz.PermNodesManage) {
		return nil, forbidden()
	}
	lock := c.nodeLock(id)
	lock.Lock()
	defer lock.Unlock()
	n, err := c.Store.Q().GetNode(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		name := trimLen(*in.Name, 100)
		if name == "" {
			return nil, apierr.New(apierr.Validation, "name must not be empty")
		}
		n.Name = name
	}
	limitsChanged := false
	if in.Limits != nil {
		if err := ValidateLimits(*in.Limits, n.Ceilings, n.Hardware); err != nil {
			return nil, err
		}
		// ram_overcommit is dashboard-only: nodes only need SetLimits when
		// a pushed limit changed.
		pushed, old := *in.Limits, n.Limits
		pushed.RAMOvercommit, old.RAMOvercommit = 0, 0
		limitsChanged = pushed != old
		n.Limits = *in.Limits
	}
	if err := c.Store.Q().UpdateNodeSettings(ctx, id, n.Name, n.Limits); err != nil {
		return nil, err
	}
	if limitsChanged {
		c.send(id, &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_SetLimits{SetLimits: &modelboxv1.SetLimits{Limits: limitsToProto(n.Limits)}}})
	}
	c.Audit(ctx, a, "node.update", "node", id, map[string]any{"name": n.Name, "limits": n.Limits})
	c.publishNode(ctx, id)
	return n, nil
}

// RevokeNode revokes a node's certificate and disconnects it.
func (c *Core) RevokeNode(ctx context.Context, a Actor, id string) (*store.Node, error) {
	if !a.P.Can(authz.PermNodesManage) {
		return nil, forbidden()
	}
	if err := c.Store.Q().RevokeNode(ctx, id); err != nil {
		return nil, err
	}
	c.disconnect(id)
	c.nodeChanged(id)
	c.Audit(ctx, a, "node.revoke", "node", id, nil)
	c.publishNode(ctx, id)
	return c.Store.Q().GetNode(ctx, id)
}

// DeleteNode deletes a node (and with force its replicas; deployments without
// another node are deleted with it).
func (c *Core) DeleteNode(ctx context.Context, a Actor, id string, force bool) error {
	if !a.P.Can(authz.PermNodesManage) {
		return forbidden()
	}
	c.createMu.Lock()
	defer c.createMu.Unlock()
	deps, err := c.Store.Q().ListNodeDeployments(ctx, id)
	if err != nil {
		return err
	}
	if len(deps) > 0 && !force {
		return apierr.New(apierr.Conflict, "node still has %d deployment(s); delete them first or use force=true", len(deps))
	}
	gone := map[string]bool{}
	err = c.Store.Tx(ctx, func(q *store.Q) error {
		if err := q.DeleteNode(ctx, id); err != nil {
			return err
		}
		for _, d := range deps {
			g, err := q.SettleDeployment(ctx, d.ID)
			if err != nil {
				return err
			}
			gone[d.ID] = g
		}
		return nil
	})
	if err != nil {
		return err
	}
	c.disconnect(id)
	c.nodeChanged(id)
	c.loadedMu.Lock()
	delete(c.loaded, id)
	c.loadedMu.Unlock()
	c.Audit(ctx, a, "node.delete", "node", id, map[string]any{"force": force, "deployments": len(deps)})
	for _, d := range deps {
		c.publishSettled(ctx, d, gone[d.ID])
	}
	c.Events.Publish(events.Event{Type: "node.deleted", Data: map[string]string{"id": id},
		Visible: func(p *authz.Principal) bool { return p.Can(authz.PermNodesRead) }})
	return nil
}

func (c *Core) nodeChanged(id string) {
	if c.OnNodeChanged != nil {
		c.OnNodeChanged(id)
	}
}

func (c *Core) publishNode(ctx context.Context, id string) {
	if c.Events.Count() == 0 {
		return
	}
	n, err := c.Store.Q().GetNode(ctx, id)
	if err != nil {
		return
	}
	deps, _ := c.Store.Q().ListNodeDeployments(ctx, id)
	c.Events.Publish(events.Event{Type: "node", Data: c.NodeView(n, deps),
		Visible: func(p *authz.Principal) bool { return p.Can(authz.PermNodesRead) }})
}

func (c *Core) publishNodeDeployments(ctx context.Context, id string) {
	if c.Events.Count() == 0 {
		return
	}
	deps, _ := c.Store.Q().ListNodeDeployments(ctx, id)
	for _, d := range deps {
		c.publishDeployment(d)
	}
}
