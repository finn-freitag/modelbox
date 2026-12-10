package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/finn-freitag/modelbox/internal/fsutil"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// StateFile is the file name of the persisted agent state in data_dir.
const StateFile = "state.json"

const stateVersion = 1

// State is the persisted agent state: the desired deployments last received
// from the dashboard (so models keep being served while the dashboard is
// unreachable), what is actually installed, and the last revision.
type State struct {
	NodeID      string
	Revision    uint64
	Limits      *modelboxv1.Limits
	Deployments map[string]*PersistedDeployment
}

// PersistedDeployment is one managed deployment.
type PersistedDeployment struct {
	// Spec is the desired deployment.
	Spec *modelboxv1.Deployment
	// Installed is the spec whose model was last ensured successfully
	// (used to garbage-collect the old model after a model change).
	Installed *modelboxv1.Deployment
	// Removing is set once the dashboard removed the deployment.
	Removing bool
}

type stateJSON struct {
	Version     int                     `json:"version"`
	NodeID      string                  `json:"node_id,omitempty"`
	Revision    uint64                  `json:"revision"`
	Limits      json.RawMessage         `json:"limits,omitempty"`
	Deployments map[string]depStateJSON `json:"deployments"`
}

type depStateJSON struct {
	Spec      json.RawMessage `json:"spec"`
	Installed json.RawMessage `json:"installed,omitempty"`
	Removing  bool            `json:"removing,omitempty"`
}

// StateStore reads and atomically writes state.json.
type StateStore struct {
	path string
	mu   sync.Mutex
}

// NewStateStore returns a store for <dir>/state.json.
func NewStateStore(dir string) *StateStore {
	return &StateStore{path: filepath.Join(dir, StateFile)}
}

// Load reads the state; a missing file yields an empty state.
func (s *StateStore) Load() (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &State{Deployments: map[string]*PersistedDeployment{}}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	var raw stateJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("state %s: %w", s.path, err)
	}
	if raw.Version != stateVersion {
		return nil, fmt.Errorf("state %s: unsupported version %d", s.path, raw.Version)
	}
	st.NodeID, st.Revision = raw.NodeID, raw.Revision
	if len(raw.Limits) > 0 {
		st.Limits = &modelboxv1.Limits{}
		if err := protojson.Unmarshal(raw.Limits, st.Limits); err != nil {
			return nil, fmt.Errorf("state: limits: %w", err)
		}
	}
	for id, d := range raw.Deployments {
		pd := &PersistedDeployment{Spec: &modelboxv1.Deployment{}, Removing: d.Removing}
		if err := protojson.Unmarshal(d.Spec, pd.Spec); err != nil {
			return nil, fmt.Errorf("state: deployment %s: %w", id, err)
		}
		if len(d.Installed) > 0 {
			pd.Installed = &modelboxv1.Deployment{}
			if err := protojson.Unmarshal(d.Installed, pd.Installed); err != nil {
				return nil, fmt.Errorf("state: deployment %s: %w", id, err)
			}
		}
		if pd.Spec.GetId() != id {
			return nil, fmt.Errorf("state: deployment key %s does not match id %q", id, pd.Spec.GetId())
		}
		st.Deployments[id] = pd
	}
	return st, nil
}

// Save writes the state atomically (mode 0600).
func (s *StateStore) Save(st *State) error {
	raw := stateJSON{Version: stateVersion, NodeID: st.NodeID, Revision: st.Revision, Deployments: map[string]depStateJSON{}}
	mo := protojson.MarshalOptions{}
	if st.Limits != nil {
		b, err := mo.Marshal(st.Limits)
		if err != nil {
			return err
		}
		raw.Limits = b
	}
	for id, d := range st.Deployments {
		spec, err := mo.Marshal(d.Spec)
		if err != nil {
			return err
		}
		e := depStateJSON{Spec: spec, Removing: d.Removing}
		if d.Installed != nil {
			if e.Installed, err = mo.Marshal(d.Installed); err != nil {
				return err
			}
		}
		raw.Deployments[id] = e
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return fsutil.WriteFileAtomic(s.path, append(data, '\n'), 0o600)
}

// cloneDep deep-copies a deployment (nil-safe).
func cloneDep(d *modelboxv1.Deployment) *modelboxv1.Deployment {
	if d == nil {
		return nil
	}
	return proto.Clone(d).(*modelboxv1.Deployment)
}
