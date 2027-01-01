package core

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/events"
	"github.com/finn-freitag/modelbox/internal/dashboard/scheduler"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// CustomModel describes a non-catalog model.
type CustomModel struct {
	Driver       string               `json:"driver"`
	Name         string               `json:"name"`
	Description  string               `json:"description"`
	ModelRef     catalog.ModelRef     `json:"model_ref"`
	Capabilities []catalog.Capability `json:"capabilities"`
	Requirements struct {
		RAM        catalog.Size `json:"ram"`
		VRAM       catalog.Size `json:"vram"`
		Disk       catalog.Size `json:"disk"`
		PrefersGPU bool         `json:"prefers_gpu"`
	} `json:"requirements"`
	SystemPrompt string `json:"system_prompt"`
}

// ReplicaInput places a deployment on a node.
type ReplicaInput struct {
	NodeID string `json:"node_id"`
	// Priority orders the nodes for requests: 1 is preferred, equal values
	// share the load. 0 = position in the list.
	Priority int `json:"priority"`
}

// MaxReplicaPriority is the highest (least preferred) priority value.
const MaxReplicaPriority = 100

// DeploymentInput is a create request. NodeID is the short form for a single
// replica; without NodeID and Replicas the scheduler picks one node.
type DeploymentInput struct {
	TemplateID     string         `json:"template_id"`
	Custom         *CustomModel   `json:"custom"`
	Slug           string         `json:"slug"`
	Name           string         `json:"name"`
	NodeID         string         `json:"node_id"`
	Replicas       []ReplicaInput `json:"replicas"`
	Defaults       options.Values `json:"defaults"`
	Limits         options.Limits `json:"limits"`
	AvailableToAll bool           `json:"available_to_all"`
	Grants         []string       `json:"grants"`
}

// PlanInput is a dry-run request: a new deployment, or with DeploymentID an
// existing one that should get more replicas.
type PlanInput struct {
	DeploymentInput
	DeploymentID string `json:"deployment_id"`
}

// DeploymentUpdate is a patch request (nil = unchanged).
type DeploymentUpdate struct {
	Slug           *string         `json:"slug"`
	Name           *string         `json:"name"`
	Defaults       *options.Values `json:"defaults"`
	Limits         *options.Limits `json:"limits"`
	AvailableToAll *bool           `json:"available_to_all"`
	Grants         *[]string       `json:"grants"`
	// Replicas replaces the set of nodes: new ones are scheduled, missing ones
	// removed, others only change their priority.
	Replicas *[]ReplicaInput `json:"replicas"`
}

var slugSanitize = regexp.MustCompile(`[^a-z0-9.-]+`)

// resolveTemplate returns the template snapshot for a create request.
func (c *Core) resolveTemplate(a Actor, in *DeploymentInput) (catalog.Template, *string, error) {
	switch {
	case in.TemplateID != "" && in.Custom != nil:
		return catalog.Template{}, nil, apierr.New(apierr.Validation, "set either template_id or custom, not both")
	case in.TemplateID != "":
		t, ok := c.Catalog.Get(in.TemplateID)
		if !ok {
			return t, nil, apierr.New(apierr.Validation, "unknown template %q", in.TemplateID)
		}
		id := t.ID
		return t, &id, nil
	case in.Custom != nil:
		if !a.P.Can(authz.PermCustomModelsCreate) {
			return catalog.Template{}, nil, forbidden()
		}
		if !c.Settings().AllowCustomModels {
			return catalog.Template{}, nil, apierr.New(apierr.Forbidden, "custom models are disabled by the administrator")
		}
		cm := in.Custom
		name := trimLen(cm.Name, 100)
		if name == "" {
			name = trimLen(customBase(cm.ModelRef), 100)
		}
		id := in.Slug
		if id == "" {
			base := customBase(cm.ModelRef)
			for _, ext := range []string{".bin", ".gguf", ".safetensors"} {
				base = strings.TrimSuffix(base, ext)
			}
			base = strings.Trim(slugSanitize.ReplaceAllString(strings.ToLower(strings.ReplaceAll(base, ":", "-")), "-"), "-.")
			if len(base) > 50 {
				base = base[len(base)-50:]
			}
			id = "custom-" + base
		}
		t := catalog.Template{
			ID: id, Name: name, Description: trimLen(cm.Description, 2000), License: "custom (see model source)",
			Capabilities: cm.Capabilities, Driver: cm.Driver, ModelRef: cm.ModelRef,
			Requirements: catalog.Requirements{RAM: cm.Requirements.RAM, VRAM: cm.Requirements.VRAM, Disk: cm.Requirements.Disk, PrefersGPU: cm.Requirements.PrefersGPU},
			SystemPrompt: cm.SystemPrompt, Tags: []string{"custom"},
		}
		if err := t.Validate(); err != nil {
			return t, nil, apierr.New(apierr.Validation, "invalid custom model: %v", err)
		}
		return t, nil, nil
	}
	return catalog.Template{}, nil, apierr.New(apierr.Validation, "template_id or custom is required")
}

// customBase is the name of the model a custom reference is about: for
// several files the main one.
func customBase(ref catalog.ModelRef) string {
	name, _, _ := strings.Cut(ref.Key(), "+")
	return name
}

// fileConflict returns the name of a file two models store under the same
// name with different contents.
func fileConflict(a, b catalog.ModelRef) string {
	if a.IsFile() && b.IsFile() && a.Filename == b.Filename && a.SHA256 != b.SHA256 {
		return a.Filename
	}
	for _, x := range a.Files {
		for _, y := range b.Files {
			if x.Filename == y.Filename && x.SHA256 != y.SHA256 && catalog.SDCPPRoles[x.Role] == catalog.SDCPPRoles[y.Role] {
				return x.Filename
			}
		}
	}
	return ""
}

// validateOptions validates deployment defaults/limits against the template
// and returns the normalized defaults.
func validateOptions(t catalog.Template, defaults options.Values, limits options.Limits) (options.Values, error) {
	if err := options.ValidateLimits(t.Driver, limits); err != nil {
		return nil, OptionError("limits", err)
	}
	nd, err := options.Normalize(t.Driver, defaults)
	if err != nil {
		return nil, OptionError("defaults", err)
	}
	eff := options.IntersectLimits(t.Limits, limits)
	if err := options.ValidateDefaults(t.Driver, nd, eff); err != nil {
		return nil, OptionError("defaults", err)
	}
	if nd == nil {
		nd = options.Values{}
	}
	return nd, nil
}

// OptionError converts an options error to an API error.
func OptionError(layer string, err error) error {
	var oe *options.Error
	if errors.As(err, &oe) {
		d := map[string]any{"option": oe.Option}
		if len(oe.Allowed) > 0 {
			d["allowed"] = oe.Allowed
		}
		if layer != "" {
			d["layer"] = layer
		}
		return (&apierr.Error{Code: apierr.InvalidOption, Message: err.Error()}).WithDetails(d)
	}
	return apierr.New(apierr.InvalidOption, "%s: %v", layer, err)
}

// parseReplicas validates a replica list and fills missing priorities.
func parseReplicas(in []ReplicaInput) ([]ReplicaInput, error) {
	if len(in) == 0 {
		return nil, apierr.New(apierr.Validation, "replicas must contain at least one node")
	}
	out := make([]ReplicaInput, 0, len(in))
	seen := map[string]bool{}
	for i, r := range in {
		if !store.ValidID(r.NodeID) {
			return nil, apierr.New(apierr.Validation, "replicas[%d]: invalid node_id", i)
		}
		if seen[r.NodeID] {
			return nil, apierr.New(apierr.Validation, "replicas[%d]: node is listed twice", i)
		}
		seen[r.NodeID] = true
		if r.Priority == 0 {
			r.Priority = min(i+1, MaxReplicaPriority)
		}
		if r.Priority < 1 || r.Priority > MaxReplicaPriority {
			return nil, apierr.New(apierr.Validation, "replicas[%d]: priority must be between 1 and %d", i, MaxReplicaPriority)
		}
		out = append(out, r)
	}
	return out, nil
}

// place checks that every node of want fits t. An empty want lets the
// scheduler pick one node.
func place(t catalog.Template, want []ReplicaInput, nodes []scheduler.Node) ([]ReplicaInput, error) {
	noCapacity := func(msg string, reasons []string) error {
		return apierr.New(apierr.NoCapacity, "%s", msg).WithDetails(map[string]any{"reasons": reasons})
	}
	if len(want) == 0 {
		sel, cands := scheduler.Plan(schedRequest(t, ""), nodes)
		if sel == "" {
			return nil, noCapacity("no node can host this model", scheduler.Reasons(cands))
		}
		return []ReplicaInput{{NodeID: sel, Priority: 1}}, nil
	}
	var bad []scheduler.Candidate
	for _, r := range want {
		if sel, cands := scheduler.Plan(schedRequest(t, r.NodeID), nodes); sel == "" {
			bad = append(bad, cands...)
		}
	}
	if len(bad) > 0 {
		msg := "the selected node cannot host this model"
		if len(want) > 1 {
			msg = fmt.Sprintf("%d of the %d selected nodes cannot host this model", len(bad), len(want))
		}
		return nil, noCapacity(msg, scheduler.Reasons(bad))
	}
	return want, nil
}

// schedulerNodes builds the scheduler snapshot.
func (c *Core) schedulerNodes(ctx context.Context, q *store.Q) ([]scheduler.Node, map[string]*store.Node, error) {
	nodes, err := q.ListNodes(ctx)
	if err != nil {
		return nil, nil, err
	}
	deps, err := q.ListDeployments(ctx)
	if err != nil {
		return nil, nil, err
	}
	reserved := map[string]scheduler.Resources{}
	for _, d := range deps {
		for _, r := range d.Replicas {
			reserved[r.NodeID] = reserved[r.NodeID].Add(templateResources(d.Template))
		}
	}
	byID := map[string]*store.Node{}
	var out []scheduler.Node
	for _, n := range nodes {
		byID[n.ID] = n
		sn := scheduler.Node{ID: n.ID, Name: n.Name, Online: c.Online(n.ID), Revoked: n.Revoked(),
			Capacity: NodeCapacity(n), Reserved: reserved[n.ID], DiskFree: n.Usage.DiskFreeBytes, HasGPU: len(n.Hardware.GPUs) > 0,
			RAMOvercommit: c.RAMOvercommit(n)}
		if sn.DiskFree == 0 {
			sn.DiskFree = n.Hardware.DiskFreeBytes
		}
		for _, d := range n.Drivers {
			sn.Drivers = append(sn.Drivers, scheduler.Driver{Name: d.Name, Healthy: d.Healthy})
		}
		out = append(out, sn)
	}
	return out, byID, nil
}

// NodeCapacity is the effective schedulable budget of a node.
func NodeCapacity(n *store.Node) scheduler.Resources {
	return scheduler.Capacity(
		scheduler.Resources{RAM: n.Limits.MaxRAMBytes, VRAM: n.Limits.MaxVRAMBytes, Disk: n.Limits.MaxDiskBytes},
		scheduler.Resources{RAM: n.Ceilings.MaxRAMBytes, VRAM: n.Ceilings.MaxVRAMBytes, Disk: n.Ceilings.MaxDiskBytes},
		scheduler.Resources{RAM: n.Hardware.RAMBytes, VRAM: n.Hardware.VRAMBytes(), Disk: n.Hardware.DiskTotalBytes},
	)
}

// NodeReserved sums the requirements of the given deployments.
func NodeReserved(deps []*store.Deployment) scheduler.Resources {
	var r scheduler.Resources
	for _, d := range deps {
		r = r.Add(templateResources(d.Template))
	}
	return r
}

func templateResources(t catalog.Template) scheduler.Resources {
	r := t.Requirements
	return scheduler.Resources{RAM: r.RAM.Bytes(), VRAM: r.VRAM.Bytes(), Disk: r.Disk.Bytes()}
}

func schedRequest(t catalog.Template, nodeID string) scheduler.Request {
	return scheduler.Request{Driver: t.Driver, PrefersGPU: t.Requirements.PrefersGPU, NodeID: nodeID, Requirements: templateResources(t)}
}

// PlanDeployment is a dry run of the placement of a new deployment or, with
// DeploymentID, of additional replicas of an existing one (nodes that already
// host it are evaluated as if it were not there).
func (c *Core) PlanDeployment(ctx context.Context, a Actor, in PlanInput) (string, []scheduler.Candidate, error) {
	if !a.P.Can(authz.PermDeploymentsCreate) {
		return "", nil, forbidden()
	}
	var t catalog.Template
	var existing *store.Deployment
	if in.DeploymentID != "" {
		if in.TemplateID != "" || in.Custom != nil {
			return "", nil, apierr.New(apierr.Validation, "set either deployment_id or a model, not both")
		}
		if !store.ValidID(in.DeploymentID) {
			return "", nil, apierr.New(apierr.Validation, "invalid deployment_id")
		}
		d, err := c.editableDeployment(ctx, a, in.DeploymentID)
		if err != nil {
			return "", nil, err
		}
		existing, t = d, d.Template
	} else {
		var err error
		if t, _, err = c.resolveTemplate(a, &in.DeploymentInput); err != nil {
			return "", nil, err
		}
	}
	nodes, _, err := c.schedulerNodes(ctx, c.Store.Q())
	if err != nil {
		return "", nil, err
	}
	if existing != nil {
		for i := range nodes {
			if existing.Replica(nodes[i].ID) != nil {
				nodes[i].Reserved = nodes[i].Reserved.Sub(templateResources(t))
				nodes[i].DiskFree = 0 // the model is (partly) on disk already
			}
		}
	}
	sel, cands := scheduler.Plan(schedRequest(t, in.NodeID), nodes)
	if cands == nil {
		cands = []scheduler.Candidate{}
	}
	return sel, cands, nil
}

// editableDeployment loads a deployment the actor may edit.
func (c *Core) editableDeployment(ctx context.Context, a Actor, id string) (*store.Deployment, error) {
	d, err := c.Store.Q().GetDeployment(ctx, id)
	if err != nil {
		return nil, err
	}
	if !a.P.CanEditDeployment(DeploymentRef(d)) {
		if a.P.CanSeeDeployment(DeploymentRef(d)) {
			return nil, forbidden()
		}
		return nil, apierr.ErrNotFound
	}
	return d, nil
}

// CreateDeployment validates, schedules, stores and pushes a deployment.
func (c *Core) CreateDeployment(ctx context.Context, a Actor, in DeploymentInput) (*store.Deployment, error) {
	if !a.P.Can(authz.PermDeploymentsCreate) {
		return nil, forbidden()
	}
	if in.Slug != "" && !catalog.ValidID(in.Slug) {
		return nil, apierr.New(apierr.Validation, "slug must match %s", catalog.IDPattern)
	}
	var want []ReplicaInput
	switch {
	case in.NodeID != "" && in.Replicas != nil:
		return nil, apierr.New(apierr.Validation, "set either node_id or replicas, not both")
	case in.NodeID != "":
		if !store.ValidID(in.NodeID) {
			return nil, apierr.New(apierr.Validation, "invalid node_id")
		}
		want = []ReplicaInput{{NodeID: in.NodeID, Priority: 1}}
	case in.Replicas != nil:
		var err error
		if want, err = parseReplicas(in.Replicas); err != nil {
			return nil, err
		}
	}
	t, tid, err := c.resolveTemplate(a, &in)
	if err != nil {
		return nil, err
	}
	defaults, err := validateOptions(t, in.Defaults, in.Limits)
	if err != nil {
		return nil, err
	}
	grants, err := validIDs(in.Grants, "grants")
	if err != nil {
		return nil, err
	}
	name := trimLen(in.Name, 100)
	if name == "" {
		name = t.Name
	}
	limits := in.Limits
	if limits == nil {
		limits = options.Limits{}
	}

	c.createMu.Lock()
	defer c.createMu.Unlock()

	q := c.Store.Q()
	slug := in.Slug
	if slug == "" {
		if slug, err = c.freeSlug(ctx, q, t.ID); err != nil {
			return nil, err
		}
	} else if taken, err := q.SlugTaken(ctx, slug); err != nil {
		return nil, err
	} else if taken {
		return nil, apierr.New(apierr.Conflict, "slug %q is already in use", slug)
	}
	if t.ModelRef.IsFile() || len(t.ModelRef.Files) > 0 {
		// Nodes store files by name: two deployments must not use the same
		// file name for different content.
		all, err := q.ListDeployments(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range all {
			if o.Driver != t.Driver {
				continue
			}
			if name := fileConflict(o.Template.ModelRef, t.ModelRef); name != "" {
				return nil, apierr.New(apierr.Conflict, "deployment %q already uses file name %q with a different sha256", o.Slug, name)
			}
		}
	}
	nodes, _, err := c.schedulerNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	placed, err := place(t, want, nodes)
	if err != nil {
		return nil, err
	}
	uid := a.P.UserID
	d := &store.Deployment{ID: store.NewID(), Slug: slug, Name: name, Driver: t.Driver, TemplateID: tid, Template: t,
		Defaults: defaults, Limits: limits, AvailableToAll: in.AvailableToAll, CreatedBy: &uid, Grants: grants}
	if d, err = c.applyReplicas(ctx, d, placed, nil, func(q *store.Q) error { return q.CreateDeployment(ctx, d) }); err != nil {
		if errors.Is(err, apierr.ErrConflict) {
			return nil, apierr.New(apierr.Conflict, "slug %q is already in use", slug)
		}
		return nil, err
	}
	c.Audit(ctx, a, "deployment.create", "deployment", d.ID, map[string]any{"slug": d.Slug, "template_id": tid, "replicas": placed, "custom": tid == nil})
	c.publishDeployment(d)
	return d, nil
}

// applyReplicas stores a change of a deployment together with its replicas
// and pushes it: save runs in the transaction first, then the put replicas
// are added or updated and the remove ones flagged, each with a new revision
// of its node. It returns the stored deployment. The caller holds createMu.
func (c *Core) applyReplicas(ctx context.Context, d *store.Deployment, put []ReplicaInput, remove []string, save func(q *store.Q) error) (*store.Deployment, error) {
	prio := map[string]int{}
	ids := slices.Clone(remove)
	for _, r := range put {
		prio[r.NodeID] = r.Priority
		ids = append(ids, r.NodeID)
	}
	unlock, ids := c.lockNodes(ids)
	defer unlock()
	err := c.Store.Tx(ctx, func(q *store.Q) error {
		if err := save(q); err != nil {
			return err
		}
		for _, id := range ids {
			rev, err := q.BumpNodeRevision(ctx, id)
			if err != nil {
				return err
			}
			if p, ok := prio[id]; ok {
				err = q.PutReplica(ctx, d.ID, store.Replica{NodeID: id, Priority: p, Revision: rev})
			} else {
				// Not found: the node confirmed an earlier removal just now.
				if err = q.MarkReplicaDeleting(ctx, d.ID, id, rev); errors.Is(err, apierr.ErrNotFound) {
					err = nil
				}
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	full, err := c.Store.Q().GetDeployment(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		r := full.Replica(id)
		switch {
		case r == nil:
		case r.Deleting:
			c.sendRemove(id, full.ID, r.Revision)
		default:
			c.sendApply(ctx, full, *r)
		}
	}
	return full, nil
}

func (c *Core) sendApply(ctx context.Context, d *store.Deployment, r store.Replica) {
	n, _ := c.Store.Q().GetNode(ctx, r.NodeID)
	c.send(r.NodeID, &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Apply{Apply: &modelboxv1.Apply{
		Revision: uint64(r.Revision), Deployment: c.deploymentProto(d, n, r.Revision)}}})
}

func (c *Core) sendRemove(nodeID, deploymentID string, rev int64) {
	c.send(nodeID, &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Remove{Remove: &modelboxv1.Remove{
		Revision: uint64(rev), DeploymentId: deploymentID}}})
}

func (c *Core) freeSlug(ctx context.Context, q *store.Q, base string) (string, error) {
	if len(base) > 58 {
		base = base[:58]
	}
	for i := 1; i < 1000; i++ {
		s := base
		if i > 1 {
			s = fmt.Sprintf("%s-%d", base, i)
		}
		taken, err := q.SlugTaken(ctx, s)
		if err != nil {
			return "", err
		}
		if !taken {
			return s, nil
		}
	}
	return "", apierr.New(apierr.Conflict, "no free slug for %q", base)
}

func validIDs(ids []string, field string) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		if !store.ValidID(id) {
			return nil, apierr.New(apierr.Validation, "%s: invalid id %q", field, id)
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// GetDeployment returns a deployment visible to the actor.
func (c *Core) GetDeployment(ctx context.Context, a Actor, id string) (*store.Deployment, error) {
	d, err := c.Store.Q().GetDeployment(ctx, id)
	if err != nil {
		return nil, err
	}
	if !a.P.CanSeeDeployment(DeploymentRef(d)) {
		return nil, apierr.ErrNotFound
	}
	return d, nil
}

// ListDeployments returns the deployments visible to the actor.
func (c *Core) ListDeployments(ctx context.Context, a Actor) ([]*store.Deployment, error) {
	if !a.P.AllowSurface(authz.SurfaceManagement) {
		return nil, forbidden()
	}
	all, err := c.Store.Q().ListDeployments(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, d := range all {
		if a.P.CanSeeDeployment(DeploymentRef(d)) {
			out = append(out, d)
		}
	}
	return out, nil
}

// UpdateDeployment applies a patch and pushes the new revision.
func (c *Core) UpdateDeployment(ctx context.Context, a Actor, id string, in DeploymentUpdate) (*store.Deployment, error) {
	c.createMu.Lock()
	defer c.createMu.Unlock()
	d, err := c.editableDeployment(ctx, a, id)
	if err != nil {
		return nil, err
	}
	if d.Deleting {
		return nil, apierr.New(apierr.Conflict, "deployment is being removed")
	}
	if in.Slug != nil {
		if !catalog.ValidID(*in.Slug) {
			return nil, apierr.New(apierr.Validation, "slug must match %s", catalog.IDPattern)
		}
		d.Slug = *in.Slug
	}
	if in.Name != nil {
		if n := trimLen(*in.Name, 100); n != "" {
			d.Name = n
		}
	}
	if in.Limits != nil {
		d.Limits = *in.Limits
		if d.Limits == nil {
			d.Limits = options.Limits{}
		}
	}
	if in.Defaults != nil {
		d.Defaults = *in.Defaults
	}
	if in.Defaults != nil || in.Limits != nil {
		nd, err := validateOptions(d.Template, d.Defaults, d.Limits)
		if err != nil {
			return nil, err
		}
		d.Defaults = nd
	}
	if in.AvailableToAll != nil {
		d.AvailableToAll = *in.AvailableToAll
	}
	var grants []string
	if in.Grants != nil {
		if grants, err = validIDs(*in.Grants, "grants"); err != nil {
			return nil, err
		}
	}

	put, remove, err := c.changeReplicas(ctx, d, in.Replicas)
	if err != nil {
		return nil, err
	}
	d, err = c.applyReplicas(ctx, d, put, remove, func(q *store.Q) error {
		if err := q.UpdateDeployment(ctx, d); err != nil {
			return err
		}
		if in.Grants != nil {
			return q.SetGrants(ctx, d.ID, grants)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, apierr.ErrConflict) {
			return nil, apierr.New(apierr.Conflict, "slug is already in use")
		}
		return nil, err
	}
	detail := map[string]any{"slug": d.Slug}
	if in.Grants != nil {
		detail["grants"] = grants
	}
	if in.AvailableToAll != nil {
		detail["available_to_all"] = *in.AvailableToAll
	}
	if in.Replicas != nil {
		detail["replicas"] = put
	}
	c.Audit(ctx, a, "deployment.update", "deployment", d.ID, detail)
	c.publishDeployment(d)
	return d, nil
}

// changeReplicas computes which replicas to store and which to remove for a
// replica list (nil = keep the current ones). Only nodes that do not host the
// deployment yet are checked by the scheduler.
func (c *Core) changeReplicas(ctx context.Context, d *store.Deployment, in *[]ReplicaInput) (put []ReplicaInput, remove []string, err error) {
	if in == nil {
		for _, r := range d.Replicas {
			if !r.Deleting {
				put = append(put, ReplicaInput{NodeID: r.NodeID, Priority: r.Priority})
			}
		}
		return put, nil, nil
	}
	if put, err = parseReplicas(*in); err != nil {
		return nil, nil, err
	}
	var added []ReplicaInput
	wanted := map[string]bool{}
	for _, r := range put {
		wanted[r.NodeID] = true
		// A replica that is still being removed keeps its reservation: taking
		// it back needs no new capacity.
		if d.Replica(r.NodeID) == nil {
			added = append(added, r)
		}
	}
	if len(added) > 0 {
		nodes, _, err := c.schedulerNodes(ctx, c.Store.Q())
		if err != nil {
			return nil, nil, err
		}
		if _, err := place(d.Template, added, nodes); err != nil {
			return nil, nil, err
		}
	}
	for _, r := range d.Replicas {
		if !wanted[r.NodeID] && !r.Deleting {
			remove = append(remove, r.NodeID)
		}
	}
	return put, remove, nil
}

// DeleteDeployment starts the removal (or drops the row with force).
func (c *Core) DeleteDeployment(ctx context.Context, a Actor, id string, force bool) (*store.Deployment, bool, error) {
	c.createMu.Lock()
	defer c.createMu.Unlock()
	d, err := c.editableDeployment(ctx, a, id)
	if err != nil {
		return nil, false, err
	}
	if force && !a.P.Can(authz.PermDeploymentsManageAll) {
		return nil, false, apierr.New(apierr.Forbidden, "only admins can force-delete")
	}
	var nodes []string
	for _, r := range d.Replicas {
		nodes = append(nodes, r.NodeID)
	}
	if force {
		err = c.forceDelete(ctx, id, nodes)
	} else {
		var full *store.Deployment
		full, err = c.applyReplicas(ctx, d, nil, nodes, func(q *store.Q) error { return q.MarkDeploymentDeleting(ctx, id) })
		if err == nil {
			d = full
		}
	}
	if err != nil {
		return nil, false, err
	}
	c.Audit(ctx, a, "deployment.delete", "deployment", id, map[string]any{"slug": d.Slug, "force": force})
	if force {
		c.publishDeploymentDeleted(d)
		return d, true, nil
	}
	c.publishDeployment(d)
	return d, false, nil
}

// forceDelete drops the row at once and tells the nodes to clean up.
func (c *Core) forceDelete(ctx context.Context, id string, nodes []string) error {
	unlock, nodes := c.lockNodes(nodes)
	defer unlock()
	revs := map[string]int64{}
	err := c.Store.Tx(ctx, func(q *store.Q) error {
		for _, n := range nodes {
			rev, err := q.BumpNodeRevision(ctx, n)
			if err != nil {
				return err
			}
			revs[n] = rev
		}
		return q.DeleteDeployment(ctx, id)
	})
	if err != nil {
		return err
	}
	for _, n := range nodes {
		c.sendRemove(n, id, revs[n])
	}
	return nil
}

// replicaRemoved finishes the removal of a replica after the node confirmed
// it. The caller holds the node lock.
func (c *Core) replicaRemoved(ctx context.Context, d *store.Deployment, nodeID string) {
	gone := false
	err := c.Store.Tx(ctx, func(q *store.Q) (err error) {
		if err = q.DeleteReplica(ctx, d.ID, nodeID); err != nil {
			return err
		}
		gone, err = q.SettleDeployment(ctx, d.ID)
		return err
	})
	if err != nil {
		if !errors.Is(err, apierr.ErrNotFound) {
			c.Log.Warn("remove replica", "deployment", d.ID, "node", nodeID, "err", err)
		}
		return
	}
	c.publishSettled(ctx, d, gone)
}

// publishSettled announces a deployment after SettleDeployment.
func (c *Core) publishSettled(ctx context.Context, d *store.Deployment, gone bool) {
	if gone {
		c.publishDeploymentDeleted(d)
	} else if now, err := c.Store.Q().GetDeployment(ctx, d.ID); err == nil {
		c.publishDeployment(now)
	}
}

// ---------------------------------------------------------------- proto

// effectiveDefaults merges template and deployment defaults bounded by the
// deployment limits and node ceilings (clamped, nothing rejected).
func (c *Core) effectiveDefaults(d *store.Deployment, n *store.Node) options.Values {
	v, err := options.MergeOptions(d.Driver, d.Template.Defaults, d.Defaults, nil,
		options.IntersectLimits(d.Template.Limits, d.Limits), NodeCeilings(n))
	if err != nil {
		c.Log.Warn("stored defaults invalid", "deployment", d.ID, "err", err)
		return options.Values{}
	}
	return v
}

// NodeCeilings are the server-side option caps derived from a node's
// effective limits (e.g. num_thread ≤ cpu_threads).
func NodeCeilings(n *store.Node) options.Limits {
	if n == nil {
		return nil
	}
	threads := n.Limits.CPUThreads
	if threads <= 0 {
		threads = n.Ceilings.CPUThreads
	}
	if threads <= 0 {
		return nil
	}
	mx := float64(threads)
	return options.Limits{"num_thread": {Max: &mx}}
}

// BytesPerContextToken is the KV-cache memory assumed per context token when
// deriving a node's num_ctx ceiling for requests (a conservative middle for
// small/medium models with f16 cache; q8_0 halves it).
const BytesPerContextToken = 128 << 10

// MinContextCeiling is the lowest num_ctx ceiling ever derived.
const MinContextCeiling = 2048

// RequestCeilings are caps for request values of adjustable
// deployment-level options derived from the node (M4): num_ctx ≤ (node
// memory budget − model size) / BytesPerContextToken. They never clamp
// deployment defaults (set by installers).
func RequestCeilings(d *store.Deployment, n *store.Node) options.Limits {
	if n == nil || d == nil {
		return nil
	}
	c := NodeCapacity(n)
	budget := c.RAM + c.VRAM - d.Template.Requirements.RAM.Bytes()
	if c.RAM+c.VRAM <= 0 {
		return nil // unknown hardware
	}
	mx := float64(max(budget/BytesPerContextToken, MinContextCeiling))
	return options.Limits{"num_ctx": {Max: &mx}}
}

// deploymentProto converts a stored deployment to the control-plane spec for
// node n (option defaults depend on the node's ceilings) with the revision of
// its replica there.
func (c *Core) deploymentProto(d *store.Deployment, n *store.Node, rev int64) *modelboxv1.Deployment {
	t := d.Template
	p := &modelboxv1.Deployment{Id: d.ID, Driver: d.Driver, Slug: d.Slug, Revision: uint64(rev),
		Requirements: &modelboxv1.Requirements{RamBytes: t.Requirements.RAM.Bytes(), VramBytes: t.Requirements.VRAM.Bytes(), DiskBytes: t.Requirements.Disk.Bytes()}}
	if d.TemplateID != nil {
		p.TemplateId = *d.TemplateID
	}
	switch {
	case len(t.ModelRef.Files) > 0:
		set := &modelboxv1.FileSet{Recipe: t.ModelRef.Recipe}
		for _, f := range t.ModelRef.Files {
			set.Files = append(set.Files, &modelboxv1.FileModel{Role: f.Role, Url: f.URL, Sha256: f.SHA256, Filename: f.Filename, SizeBytes: f.Size})
		}
		p.ModelRef = &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Files{Files: set}}
	case t.ModelRef.IsFile():
		p.ModelRef = &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_File{File: &modelboxv1.FileModel{Url: t.ModelRef.URL, Sha256: t.ModelRef.SHA256, Filename: t.ModelRef.Filename}}}
	default:
		p.ModelRef = &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Ollama{Ollama: &modelboxv1.OllamaModel{Name: t.ModelRef.Name, Digest: t.ModelRef.Digest}}}
	}
	p.LoadParams = loadParams(d.Driver, c.effectiveDefaults(d, n))
	return p
}

// loadParams extracts load-time options.
func loadParams(driver string, v options.Values) *modelboxv1.LoadParams {
	lp := &modelboxv1.LoadParams{Extra: map[string]string{}}
	i32 := func(name string) *int32 {
		if x, ok := v[name].(int64); ok {
			y := int32(x)
			return &y
		}
		return nil
	}
	lp.NumCtx, lp.NumGpu, lp.NumThread, lp.NumBatch, lp.MainGpu = i32("num_ctx"), i32("num_gpu"), i32("num_thread"), i32("num_batch"), i32("main_gpu")
	if b, ok := v["use_mmap"].(bool); ok {
		lp.UseMmap = &b
	}
	if ka, ok := v["keep_alive"]; ok {
		var s string
		switch x := ka.(type) {
		case string:
			s = x
		case int64:
			s = fmt.Sprintf("%ds", x)
			if x < 0 {
				s = "-1"
			}
		}
		if s != "" {
			lp.KeepAlive = &s
		}
	}
	// Other load-time options travel in extra.
	for name, val := range v {
		spec, ok := options.Lookup(driver, name)
		if !ok || !spec.LoadTime {
			continue
		}
		switch name {
		case "num_ctx", "num_gpu", "num_thread", "num_batch", "main_gpu", "use_mmap", "keep_alive":
			continue
		}
		lp.Extra[name] = options.FormatValue(val)
	}
	return lp
}

// ---------------------------------------------------------------- events

func (c *Core) publishDeployment(d *store.Deployment) {
	dc := *d // payloads are rendered later, per subscriber
	d = &dc
	ref := DeploymentRef(d)
	c.Events.Publish(events.Event{Type: "deployment", Data: c.DeploymentView(d, nil),
		// The UI replaces its cached deployment with the event payload, so the
		// payload must be the subscriber's view like the REST responses
		// (can_edit; reduced view for plain users).
		For:     func(p *authz.Principal) any { return c.DeploymentView(d, p) },
		Visible: func(p *authz.Principal) bool { return p.CanSeeDeployment(ref) }})
}

func (c *Core) publishDeploymentDeleted(d *store.Deployment) {
	ref := DeploymentRef(d)
	c.Events.Publish(events.Event{Type: "deployment.deleted", Data: map[string]string{"id": d.ID},
		Visible: func(p *authz.Principal) bool { return p.CanSeeDeployment(ref) }})
}
