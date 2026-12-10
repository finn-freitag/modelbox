package core

import (
	"context"
	"errors"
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
	adv := strings.TrimSpace(req.GetAdvertiseUrl())
	u, err := url.Parse(adv)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return nil, status.Error(codes.InvalidArgument, "advertise_url must be https://host:port")
	}
	host, err := pki.HostFromURL(adv)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "advertise_url: invalid host")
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
	return store.Limits{MaxRAMBytes: l.GetMaxRamBytes(), MaxVRAMBytes: l.GetMaxVramBytes(), MaxDiskBytes: l.GetMaxDiskBytes(),
		MaxLoadedModels: l.GetMaxLoadedModels(), NumParallel: l.GetNumParallel(), CPUThreads: l.GetCpuThreads()}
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
		if u, err := url.Parse(adv); err != nil || u.Scheme != "https" || u.Host == "" {
			return status.Error(codes.InvalidArgument, "advertise_url must be an https URL")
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
	hw := h.GetHardware()
	n.Hardware = store.Hardware{CPUCores: hw.GetCpuCores(), RAMBytes: hw.GetRamBytes(), DiskFreeBytes: hw.GetDiskFreeBytes(),
		DiskTotalBytes: hw.GetDiskTotalBytes(), OS: trimLen(hw.GetOs(), 32), Arch: trimLen(hw.GetArch(), 32), GPUs: []store.GPU{}}
	for _, g := range hw.GetGpus() {
		n.Hardware.GPUs = append(n.Hardware.GPUs, store.GPU{Vendor: trimLen(g.GetVendor(), 32), Name: trimLen(g.GetName(), 100), VRAMBytes: g.GetVramBytes()})
	}
	n.Drivers = driversFromProto(h.GetDrivers())
	n.Ceilings = limitsFromProto(h.GetCeilings())
	if hn := trimLen(h.GetHostname(), 100); hn != "" {
		n.Hostname = hn
	}
	if adv != "" && adv != n.AdvertiseURL {
		n.AdvertiseURL = adv
		defer c.nodeChanged(nodeID)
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
		if d.Deleting {
			if st == nil || st.GetPhase() == modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVED {
				if err := q.DeleteDeployment(ctx, d.ID); err == nil {
					c.publishDeploymentDeleted(d)
				}
			}
			continue
		}
		if st != nil {
			_, _ = q.UpdateDeploymentStatus(ctx, nodeID, d.ID, PhaseName(st.GetPhase()), st.GetProgressBytes(), st.GetTotalBytes(), st.GetMessage(), int64(st.GetRevision()))
		}
		desired = append(desired, c.deploymentProto(d, n))
	}
	rev := n.Revision
	if int64(h.GetLastRevision()) > rev {
		// The agent has seen a newer revision than we know (e.g. DB restored):
		// move ahead so our messages are not ignored.
		for int64(h.GetLastRevision()) >= rev {
			if rev, err = q.BumpNodeRevision(ctx, nodeID); err != nil {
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
		if err != nil || d.NodeID != nodeID {
			return
		}
		if d.Deleting {
			if err := q.DeleteDeployment(ctx, id); err == nil {
				c.publishDeploymentDeleted(d)
			}
			return
		}
		// The agent dropped a deployment we still want (e.g. it processed an
		// out-of-date Remove): re-apply it with a fresh revision.
		err = c.Store.Tx(ctx, func(tq *store.Q) error {
			rev, err := tq.BumpNodeRevision(ctx, nodeID)
			if err != nil {
				return err
			}
			d.Revision = rev
			return tq.UpdateDeployment(ctx, d)
		})
		if err == nil {
			c.send(nodeID, &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Apply{Apply: &modelboxv1.Apply{Revision: uint64(d.Revision), Deployment: c.DeploymentProto(ctx, d)}}})
		}
		return
	}
	ok, err := q.UpdateDeploymentStatus(ctx, nodeID, id, PhaseName(st.GetPhase()), st.GetProgressBytes(), st.GetTotalBytes(), st.GetMessage(), int64(st.GetRevision()))
	if err != nil {
		c.Log.Warn("store deployment status", "deployment", id, "err", err)
		return
	}
	if !ok {
		// Unknown deployment: tell the agent to drop it.
		lock := c.nodeLock(nodeID)
		lock.Lock()
		if rev, err := q.BumpNodeRevision(ctx, nodeID); err == nil {
			c.send(nodeID, &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Remove{Remove: &modelboxv1.Remove{Revision: uint64(rev), DeploymentId: id}}})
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
	u := store.NodeUsage{RAMUsedBytes: hb.GetRamUsedBytes(), VRAMUsedBytes: hb.GetVramUsedBytes(), DiskUsedBytes: hb.GetDiskUsedBytes(),
		DiskFreeBytes: hb.GetDiskFreeBytes(), UpdatedAt: &now}
	loaded := []store.LoadedModel{}
	for _, m := range hb.GetLoadedModels() {
		if len(loaded) >= 64 {
			break
		}
		lm := store.LoadedModel{Driver: trimLen(m.GetDriver(), 32), Model: trimLen(m.GetModel(), 200), SizeBytes: m.GetSizeBytes(), VRAMBytes: m.GetVramBytes()}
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
	c.publishNode(ctx, nodeID)
}

// Touch records liveness (Pong).
func (c *Core) Touch(ctx context.Context, nodeID string) { _ = c.Store.Q().TouchNode(ctx, nodeID) }

// Renew signs a renewal CSR for a connected node.
func (c *Core) Renew(ctx context.Context, nodeID string, csr []byte) *modelboxv1.RenewResponse {
	n, err := c.Store.Q().GetNode(ctx, nodeID)
	if err != nil || n.Revoked() {
		return &modelboxv1.RenewResponse{Error: "node revoked"}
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
	return nil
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
		limitsChanged = *in.Limits != n.Limits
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

// DeleteNode deletes a node (and with force its deployments).
func (c *Core) DeleteNode(ctx context.Context, a Actor, id string, force bool) error {
	if !a.P.Can(authz.PermNodesManage) {
		return forbidden()
	}
	deps, err := c.Store.Q().ListNodeDeployments(ctx, id)
	if err != nil {
		return err
	}
	if len(deps) > 0 && !force {
		return apierr.New(apierr.Conflict, "node still has %d deployment(s); delete them first or use force=true", len(deps))
	}
	if err := c.Store.Q().DeleteNode(ctx, id); err != nil {
		return err
	}
	c.disconnect(id)
	c.nodeChanged(id)
	c.Audit(ctx, a, "node.delete", "node", id, map[string]any{"force": force, "deployments": len(deps)})
	for _, d := range deps {
		c.publishDeploymentDeleted(d)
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
