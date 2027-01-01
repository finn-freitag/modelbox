package core

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/events"
	"github.com/finn-freitag/modelbox/internal/dashboard/scheduler"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// DeploymentStatusView is the status part of DeploymentView.
type DeploymentStatusView struct {
	Phase           string    `json:"phase"`
	ProgressBytes   int64     `json:"progress_bytes"`
	TotalBytes      int64     `json:"total_bytes"`
	Message         string    `json:"message"`
	UpdatedAt       time.Time `json:"updated_at"`
	AppliedRevision int64     `json:"applied_revision"`
}

// ReplicaView is the placement of a deployment on one node.
type ReplicaView struct {
	NodeID     string `json:"node_id"`
	NodeName   string `json:"node_name"`
	NodeOnline bool   `json:"node_online"`
	// Priority: 1 = preferred; equal values share the load.
	Priority int                  `json:"priority"`
	Revision int64                `json:"revision"`
	Status   DeploymentStatusView `json:"status"`
	// InFlight is the number of requests running on this node.
	InFlight int `json:"in_flight"`
}

// DeploymentView is the API representation of a deployment. NodeID, NodeName
// and NodeOnline describe the preferred replica, Revision and Status the one
// that represents the deployment (the first ready one, else the preferred).
type DeploymentView struct {
	ID             string               `json:"id"`
	Slug           string               `json:"slug"`
	Name           string               `json:"name"`
	Description    string               `json:"description"`
	TemplateID     *string              `json:"template_id"`
	Custom         bool                 `json:"custom"`
	Driver         string               `json:"driver"`
	Capabilities   []catalog.Capability `json:"capabilities"`
	MCPTools       []string             `json:"mcp_tools"`
	ModelRef       catalog.ModelRef     `json:"model_ref"`
	Requirements   catalog.Requirements `json:"requirements"`
	Template       catalog.Template     `json:"template"`
	NodeID         string               `json:"node_id"`
	NodeName       string               `json:"node_name,omitempty"`
	NodeOnline     bool                 `json:"node_online"`
	Replicas       []ReplicaView        `json:"replicas,omitempty"`
	Defaults       options.Values       `json:"defaults"`
	Limits         options.Limits       `json:"limits"`
	AvailableToAll bool                 `json:"available_to_all"`
	Grants         []string             `json:"grants"`
	CreatedBy      *string              `json:"created_by"`
	CreatedByEmail string               `json:"created_by_email,omitempty"`
	Revision       int64                `json:"revision"`
	Status         DeploymentStatusView `json:"status"`
	// Load is the current request load (installers and above only).
	Load      *LoadView `json:"load,omitempty"`
	CanEdit   *bool     `json:"can_edit,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DeploymentView converts a deployment; p (optional) fills can_edit and,
// for principals below installer, reduces the view to what a model user needs
// (L3): no nodes (id, name, replicas), no creator, and grants only listing the caller.
func (c *Core) DeploymentView(d *store.Deployment, p *authz.Principal) DeploymentView {
	t := d.Template
	prim, st := d.Primary(), d.Status()
	v := DeploymentView{ID: d.ID, Slug: d.Slug, Name: d.Name, Description: t.Description, TemplateID: d.TemplateID, Custom: d.TemplateID == nil,
		Driver: d.Driver, Capabilities: t.Capabilities, MCPTools: t.EffectiveMCPTools(), ModelRef: t.ModelRef, Requirements: t.Requirements,
		Template: t, NodeID: prim.NodeID, NodeName: prim.NodeName, NodeOnline: c.Online(prim.NodeID), Defaults: d.Defaults, Limits: d.Limits,
		AvailableToAll: d.AvailableToAll, Grants: d.Grants, CreatedBy: d.CreatedBy, CreatedByEmail: d.CreatedByEmail, Revision: st.Revision,
		Status:    statusView(st, d.Phase()),
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt}
	if v.Defaults == nil {
		v.Defaults = options.Values{}
	}
	if v.Limits == nil {
		v.Limits = options.Limits{}
	}
	if v.MCPTools == nil {
		v.MCPTools = []string{}
	}
	var inFlight map[string]int
	queued := 0
	if c.LoadStats != nil {
		inFlight, queued = c.LoadStats(d.ID)
	}
	for _, r := range d.Replicas {
		v.Replicas = append(v.Replicas, ReplicaView{NodeID: r.NodeID, NodeName: r.NodeName, NodeOnline: c.Online(r.NodeID), Priority: r.Priority,
			Revision: r.Revision, Status: statusView(r, r.Phase), InFlight: inFlight[r.NodeID]})
	}
	if p != nil {
		e := p.CanEditDeployment(DeploymentRef(d))
		v.CanEdit = &e
		if p.Role.AtLeast(authz.RoleInstaller) && c.LoadStats != nil {
			v.Load = &LoadView{Queued: queued}
			for _, n := range inFlight {
				v.Load.InFlight += n
			}
		}
		if !p.Role.AtLeast(authz.RoleInstaller) {
			v.NodeID, v.NodeName, v.CreatedByEmail = "", "", ""
			v.NodeOnline = v.NodeOnline || c.anyReady(d)
			v.Replicas = nil
			v.Grants = []string{}
			if slices.Contains(d.Grants, p.UserID) {
				v.Grants = []string{p.UserID}
			}
			if v.CreatedBy != nil && *v.CreatedBy != p.UserID {
				v.CreatedBy = nil
			}
		}
	}
	if v.Grants == nil {
		v.Grants = []string{}
	}
	return v
}

func statusView(r store.Replica, phase string) DeploymentStatusView {
	return DeploymentStatusView{Phase: phase, ProgressBytes: r.ProgressBytes, TotalBytes: r.TotalBytes, Message: r.StatusMessage,
		UpdatedAt: r.StatusUpdatedAt, AppliedRevision: r.StatusRevision}
}

// anyReady reports whether some online node has the deployment ready.
func (c *Core) anyReady(d *store.Deployment) bool {
	return slices.ContainsFunc(d.Replicas, func(r store.Replica) bool {
		return !r.Deleting && r.Phase == store.PhaseReady && c.Online(r.NodeID)
	})
}

// LoadView is the request load of a deployment: requests sent to its
// backends and requests waiting for a slot on the dashboard.
type LoadView struct {
	InFlight int `json:"in_flight"`
	Queued   int `json:"queued"`
}

// NodeView is the API representation of a node.
type NodeView struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Hostname     string              `json:"hostname"`
	AdvertiseURL string              `json:"advertise_url"`
	AgentVersion string              `json:"agent_version"`
	Online       bool                `json:"online"`
	Revoked      bool                `json:"revoked"`
	ConnectedAt  *time.Time          `json:"connected_at"`
	LastSeenAt   *time.Time          `json:"last_seen_at"`
	CertNotAfter *time.Time          `json:"cert_not_after"`
	Hardware     store.Hardware      `json:"hardware"`
	Drivers      []store.DriverInfo  `json:"drivers"`
	Ceilings     store.Limits        `json:"ceilings"`
	Limits       store.Limits        `json:"limits"`
	Usage        store.NodeUsage     `json:"usage"`
	LoadedModels []store.LoadedModel `json:"loaded_models"`
	Capacity     scheduler.Resources `json:"capacity"`
	Reserved     scheduler.Resources `json:"reserved"`
	// RAMOvercommit is the effective overcommit ratio; SchedulableRAM =
	// capacity.ram_bytes × ram_overcommit is what reservations may use.
	RAMOvercommit   float64   `json:"ram_overcommit"`
	SchedulableRAM  int64     `json:"schedulable_ram_bytes"`
	DeploymentCount int       `json:"deployment_count"`
	Revision        int64     `json:"revision"`
	CreatedAt       time.Time `json:"created_at"`
}

// NodeView converts a node; deps are its deployments.
func (c *Core) NodeView(n *store.Node, deps []*store.Deployment) NodeView {
	return NodeView{ID: n.ID, Name: n.Name, Hostname: n.Hostname, AdvertiseURL: n.AdvertiseURL, AgentVersion: n.AgentVersion,
		Online: c.Online(n.ID), Revoked: n.Revoked(), ConnectedAt: n.ConnectedAt, LastSeenAt: n.LastSeenAt, CertNotAfter: n.CertNotAfter,
		Hardware: n.Hardware, Drivers: n.Drivers, Ceilings: n.Ceilings, Limits: n.Limits, Usage: n.Usage, LoadedModels: n.LoadedModels,
		Capacity: NodeCapacity(n), Reserved: NodeReserved(deps), RAMOvercommit: c.RAMOvercommit(n),
		SchedulableRAM: scheduler.Schedulable(NodeCapacity(n).RAM, c.RAMOvercommit(n)), DeploymentCount: len(deps), Revision: n.Revision, CreatedAt: n.CreatedAt}
}

// ---------------------------------------------------------------- models (inference)

// ModelInfo is the native API view of a usable model.
type ModelInfo struct {
	ID           string               `json:"id"`
	Slug         string               `json:"slug"`
	Name         string               `json:"name"`
	Description  string               `json:"description"`
	TemplateID   *string              `json:"template_id"`
	Driver       string               `json:"driver"`
	Capabilities []catalog.Capability `json:"capabilities"`
	MCPTools     []string             `json:"mcp_tools"`
	Ready        bool                 `json:"ready"`
	Phase        string               `json:"phase"`
	Defaults     options.Values       `json:"defaults"`
	Limits       options.Limits       `json:"limits"`
	SystemPrompt string               `json:"system_prompt,omitempty"`
	License      string               `json:"license"`
	Endpoints    map[string]string    `json:"endpoints"`
	CreatedAt    time.Time            `json:"-"`
}

// Model is a resolved, usable deployment together with its nodes.
type Model struct {
	D *store.Deployment
	// N is the node whose limits describe the model (ModelInfo, schemas): the
	// preferred ready replica's, else the preferred one's.
	N *store.Node
	// Nodes are the candidates for requests: the replicas that are not being
	// removed, by priority.
	Nodes []ModelNode
}

// ModelNode is one node a model can run on.
type ModelNode struct {
	N        *store.Node
	Priority int
	// Ready: the model is installed and the node connected and not revoked.
	Ready bool
}

// newModel combines a deployment with its nodes.
func (c *Core) newModel(d *store.Deployment, nodes map[string]*store.Node) Model {
	m := Model{D: d}
	for _, r := range d.Replicas {
		n := nodes[r.NodeID]
		if n == nil || r.Deleting {
			continue
		}
		mn := ModelNode{N: n, Priority: r.Priority, Ready: !d.Deleting && r.Phase == store.PhaseReady && !n.Revoked() && c.Online(n.ID)}
		if m.N == nil || (mn.Ready && !c.Ready(m)) {
			m.N = n
		}
		m.Nodes = append(m.Nodes, mn)
	}
	return m
}

// Ready reports whether inference can be routed to at least one node.
func (c *Core) Ready(m Model) bool {
	return slices.ContainsFunc(m.Nodes, func(n ModelNode) bool { return n.Ready })
}

// EffectiveDefaults are template+deployment defaults (clamped).
func (c *Core) EffectiveDefaults(m Model) options.Values { return c.effectiveDefaults(m.D, m.N) }

// EffectiveLimits are template ∩ deployment limits ∩ node ceilings.
func (c *Core) EffectiveLimits(m Model) options.Limits {
	return options.IntersectLimits(m.D.Template.Limits, m.D.Limits, NodeCeilings(m.N))
}

// ModelInfo builds the native API view.
func (c *Core) ModelInfo(m Model) ModelInfo {
	d := m.D
	t := d.Template
	mi := ModelInfo{ID: d.ID, Slug: d.Slug, Name: d.Name, Description: t.Description, TemplateID: d.TemplateID, Driver: d.Driver,
		Capabilities: t.Capabilities, MCPTools: t.EffectiveMCPTools(), Ready: c.Ready(m), Phase: d.Phase(),
		Defaults: c.EffectiveDefaults(m), Limits: c.EffectiveLimits(m), SystemPrompt: t.SystemPrompt, License: t.License,
		Endpoints: map[string]string{"native": "/api/v1/models/" + d.Slug, "openai_model": d.Slug, "mcp": "/mcp/" + d.Slug}, CreatedAt: d.CreatedAt}
	if mi.Limits == nil {
		mi.Limits = options.Limits{}
	}
	if mi.MCPTools == nil {
		mi.MCPTools = []string{}
	}
	return mi
}

// OptionsSchema returns the JSON Schema of the options a caller may send
// for a model (deployment-level options only where adjustable).
func (c *Core) OptionsSchema(m Model) map[string]any {
	s, err := options.RequestSchema(m.D.Driver, c.EffectiveDefaults(m), c.EffectiveLimits(m), RequestCeilings(m.D, m.N))
	if err != nil {
		return map[string]any{"type": "object"}
	}
	catalog.TrimSchema(m.D.Driver, m.D.Template.Capabilities, s)
	return s
}

// ResolveModel returns the deployment with slug if p may use it on surface s.
// Inaccessible and unknown slugs both yield not_found.
func (c *Core) ResolveModel(ctx context.Context, p *authz.Principal, s authz.Surface, slug string) (Model, error) {
	if !p.AllowSurface(s) {
		return Model{}, apierr.New(apierr.Forbidden, "this credential cannot be used here (missing scope)")
	}
	if !catalog.ValidID(slug) {
		return Model{}, apierr.New(apierr.NotFound, "model %q not found", slug)
	}
	d, err := c.Store.Q().GetDeploymentBySlug(ctx, slug)
	if err != nil || d.Deleting || !p.CanUseModel(DeploymentRef(d)) {
		if err != nil && err != apierr.ErrNotFound {
			return Model{}, err
		}
		return Model{}, apierr.New(apierr.NotFound, "model %q not found", slug)
	}
	nodes := map[string]*store.Node{}
	for _, r := range d.Replicas {
		n, err := c.Store.Q().GetNode(ctx, r.NodeID)
		if errors.Is(err, apierr.ErrNotFound) {
			continue // deleted in the meantime
		}
		if err != nil {
			return Model{}, err
		}
		nodes[n.ID] = n
	}
	return c.newModel(d, nodes), nil
}

// AccessibleModels lists deployments p may use on surface s.
func (c *Core) AccessibleModels(ctx context.Context, p *authz.Principal, s authz.Surface) ([]Model, error) {
	if !p.AllowSurface(s) {
		return nil, apierr.New(apierr.Forbidden, "this credential cannot be used here (missing scope)")
	}
	deps, err := c.Store.Q().ListDeployments(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := c.Store.Q().ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]*store.Node{}
	for _, n := range nodes {
		byID[n.ID] = n
	}
	var out []Model
	for _, d := range deps {
		if !d.Deleting && p.CanUseModel(DeploymentRef(d)) {
			out = append(out, c.newModel(d, byID))
		}
	}
	return out, nil
}

// CatalogEntry is a template with source info.
type CatalogEntry struct {
	catalog.Template
	Source          string `json:"source"`
	DeploymentCount int    `json:"deployment_count"`
}

// CatalogView returns the merged catalog for installers.
func (c *Core) CatalogView(ctx context.Context, a Actor) ([]CatalogEntry, error) {
	if !a.P.Can(authz.PermCatalogRead) {
		return nil, forbidden()
	}
	counts, err := c.Store.Q().CountTemplateDeployments(ctx)
	if err != nil {
		return nil, err
	}
	out := []CatalogEntry{}
	for _, t := range c.Catalog.Catalog().Templates {
		out = append(out, CatalogEntry{Template: t, Source: c.Catalog.Origin(t.ID), DeploymentCount: counts[t.ID]})
	}
	return out, nil
}

// PublishCatalog notifies installers that the catalog was reloaded.
func (c *Core) PublishCatalog() {
	c.Events.Publish(events.Event{Type: "catalog", Data: map[string]any{"generated_at": c.Catalog.Catalog().GeneratedAt},
		Visible: func(p *authz.Principal) bool { return p.Can(authz.PermCatalogRead) }})
}
