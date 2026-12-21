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

// DeploymentInput is a create request.
type DeploymentInput struct {
	TemplateID     string         `json:"template_id"`
	Custom         *CustomModel   `json:"custom"`
	Slug           string         `json:"slug"`
	Name           string         `json:"name"`
	NodeID         string         `json:"node_id"`
	Defaults       options.Values `json:"defaults"`
	Limits         options.Limits `json:"limits"`
	AvailableToAll bool           `json:"available_to_all"`
	Grants         []string       `json:"grants"`
}

// DeploymentUpdate is a patch request (nil = unchanged).
type DeploymentUpdate struct {
	Slug           *string         `json:"slug"`
	Name           *string         `json:"name"`
	Defaults       *options.Values `json:"defaults"`
	Limits         *options.Limits `json:"limits"`
	AvailableToAll *bool           `json:"available_to_all"`
	Grants         *[]string       `json:"grants"`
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
			name = cm.ModelRef.Name
			if name == "" {
				name = cm.ModelRef.Filename
			}
		}
		id := in.Slug
		if id == "" {
			base := cm.ModelRef.Name
			if base == "" {
				base = strings.TrimSuffix(strings.TrimSuffix(cm.ModelRef.Filename, ".bin"), ".gguf")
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
		r := d.Template.Requirements
		reserved[d.NodeID] = reserved[d.NodeID].Add(scheduler.Resources{RAM: r.RAM.Bytes(), VRAM: r.VRAM.Bytes(), Disk: r.Disk.Bytes()})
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
		q := d.Template.Requirements
		r = r.Add(scheduler.Resources{RAM: q.RAM.Bytes(), VRAM: q.VRAM.Bytes(), Disk: q.Disk.Bytes()})
	}
	return r
}

func schedRequest(t catalog.Template, nodeID string) scheduler.Request {
	return scheduler.Request{Driver: t.Driver, PrefersGPU: t.Requirements.PrefersGPU, NodeID: nodeID,
		Requirements: scheduler.Resources{RAM: t.Requirements.RAM.Bytes(), VRAM: t.Requirements.VRAM.Bytes(), Disk: t.Requirements.Disk.Bytes()}}
}

// PlanDeployment is a dry run of CreateDeployment's placement.
func (c *Core) PlanDeployment(ctx context.Context, a Actor, in DeploymentInput) (string, []scheduler.Candidate, error) {
	if !a.P.Can(authz.PermDeploymentsCreate) {
		return "", nil, forbidden()
	}
	t, _, err := c.resolveTemplate(a, &in)
	if err != nil {
		return "", nil, err
	}
	nodes, _, err := c.schedulerNodes(ctx, c.Store.Q())
	if err != nil {
		return "", nil, err
	}
	sel, cands := scheduler.Plan(schedRequest(t, in.NodeID), nodes)
	if cands == nil {
		cands = []scheduler.Candidate{}
	}
	return sel, cands, nil
}

// CreateDeployment validates, schedules, stores and pushes a deployment.
func (c *Core) CreateDeployment(ctx context.Context, a Actor, in DeploymentInput) (*store.Deployment, error) {
	if !a.P.Can(authz.PermDeploymentsCreate) {
		return nil, forbidden()
	}
	if in.Slug != "" && !catalog.ValidID(in.Slug) {
		return nil, apierr.New(apierr.Validation, "slug must match %s", catalog.IDPattern)
	}
	if in.NodeID != "" && !store.ValidID(in.NodeID) {
		return nil, apierr.New(apierr.Validation, "invalid node_id")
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
	if t.ModelRef.IsFile() {
		// Nodes store whisper files by name: two deployments must not use the
		// same file name for different content.
		all, err := q.ListDeployments(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range all {
			r := o.Template.ModelRef
			if r.IsFile() && r.Filename == t.ModelRef.Filename && r.SHA256 != t.ModelRef.SHA256 {
				return nil, apierr.New(apierr.Conflict, "deployment %q already uses file name %q with a different sha256", o.Slug, r.Filename)
			}
		}
	}
	nodes, _, err := c.schedulerNodes(ctx, q)
	if err != nil {
		return nil, err
	}
	sel, cands := scheduler.Plan(schedRequest(t, in.NodeID), nodes)
	if sel == "" {
		return nil, apierr.New(apierr.NoCapacity, "no node can host this model").WithDetails(map[string]any{"reasons": scheduler.Reasons(cands)})
	}
	uid := a.P.UserID
	d := &store.Deployment{ID: store.NewID(), Slug: slug, Name: name, NodeID: sel, Driver: t.Driver, TemplateID: tid, Template: t,
		Defaults: defaults, Limits: limits, AvailableToAll: in.AvailableToAll, CreatedBy: &uid, Grants: grants}

	lock := c.nodeLock(sel)
	lock.Lock()
	err = c.Store.Tx(ctx, func(q *store.Q) error {
		rev, err := q.BumpNodeRevision(ctx, sel)
		if err != nil {
			return err
		}
		d.Revision = rev
		return q.CreateDeployment(ctx, d)
	})
	if err == nil {
		var full *store.Deployment
		if full, err = c.Store.Q().GetDeployment(ctx, d.ID); err == nil {
			d = full
			c.send(sel, &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Apply{Apply: &modelboxv1.Apply{Revision: uint64(d.Revision), Deployment: c.DeploymentProto(ctx, d)}}})
		}
	}
	lock.Unlock()
	if err != nil {
		if errors.Is(err, apierr.ErrConflict) {
			return nil, apierr.New(apierr.Conflict, "slug %q is already in use", slug)
		}
		return nil, err
	}
	c.Audit(ctx, a, "deployment.create", "deployment", d.ID, map[string]any{"slug": d.Slug, "template_id": tid, "node_id": sel, "custom": tid == nil})
	c.publishDeployment(d)
	return d, nil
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

	lock := c.nodeLock(d.NodeID)
	lock.Lock()
	err = c.Store.Tx(ctx, func(q *store.Q) error {
		rev, err := q.BumpNodeRevision(ctx, d.NodeID)
		if err != nil {
			return err
		}
		d.Revision = rev
		if err := q.UpdateDeployment(ctx, d); err != nil {
			return err
		}
		if in.Grants != nil {
			return q.SetGrants(ctx, d.ID, grants)
		}
		return nil
	})
	if err == nil {
		if d, err = c.Store.Q().GetDeployment(ctx, id); err == nil {
			c.send(d.NodeID, &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Apply{Apply: &modelboxv1.Apply{Revision: uint64(d.Revision), Deployment: c.DeploymentProto(ctx, d)}}})
		}
	}
	lock.Unlock()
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
	c.Audit(ctx, a, "deployment.update", "deployment", d.ID, detail)
	c.publishDeployment(d)
	return d, nil
}

// DeleteDeployment starts the removal (or drops the row with force).
func (c *Core) DeleteDeployment(ctx context.Context, a Actor, id string, force bool) (*store.Deployment, bool, error) {
	d, err := c.Store.Q().GetDeployment(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if !a.P.CanEditDeployment(DeploymentRef(d)) {
		if a.P.CanSeeDeployment(DeploymentRef(d)) {
			return nil, false, forbidden()
		}
		return nil, false, apierr.ErrNotFound
	}
	if force && !a.P.Can(authz.PermDeploymentsManageAll) {
		return nil, false, apierr.New(apierr.Forbidden, "only admins can force-delete")
	}
	lock := c.nodeLock(d.NodeID)
	lock.Lock()
	err = c.Store.Tx(ctx, func(q *store.Q) error {
		rev, err := q.BumpNodeRevision(ctx, d.NodeID)
		if err != nil {
			return err
		}
		d.Revision = rev
		if force {
			return q.DeleteDeployment(ctx, id)
		}
		return q.MarkDeploymentDeleting(ctx, id, rev)
	})
	if err == nil {
		c.send(d.NodeID, &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Remove{Remove: &modelboxv1.Remove{Revision: uint64(d.Revision), DeploymentId: id}}})
	}
	lock.Unlock()
	if err != nil {
		return nil, false, err
	}
	c.Audit(ctx, a, "deployment.delete", "deployment", id, map[string]any{"slug": d.Slug, "force": force})
	if force {
		c.publishDeploymentDeleted(d)
		return d, true, nil
	}
	d.Deleting, d.Phase = true, store.PhaseRemoving
	c.publishDeployment(d)
	return d, false, nil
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

// DeploymentProto converts a stored deployment to the control-plane spec.
func (c *Core) DeploymentProto(ctx context.Context, d *store.Deployment) *modelboxv1.Deployment {
	n, _ := c.Store.Q().GetNode(ctx, d.NodeID)
	return c.deploymentProto(d, n)
}

func (c *Core) deploymentProto(d *store.Deployment, n *store.Node) *modelboxv1.Deployment {
	t := d.Template
	p := &modelboxv1.Deployment{Id: d.ID, Driver: d.Driver, Slug: d.Slug, Revision: uint64(d.Revision),
		Requirements: &modelboxv1.Requirements{RamBytes: t.Requirements.RAM.Bytes(), VramBytes: t.Requirements.VRAM.Bytes(), DiskBytes: t.Requirements.Disk.Bytes()}}
	if d.TemplateID != nil {
		p.TemplateId = *d.TemplateID
	}
	if t.ModelRef.IsFile() {
		p.ModelRef = &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_File{File: &modelboxv1.FileModel{Url: t.ModelRef.URL, Sha256: t.ModelRef.SHA256, Filename: t.ModelRef.Filename}}}
	} else {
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
