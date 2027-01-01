package server

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// ActiveAgentRun represents a currently executing agent turn or tool invocation.
type ActiveAgentRun struct {
	RunID       string    `json:"run_id"`
	DocID       string    `json:"doc_id"`
	DocTitle    string    `json:"doc_title,omitempty"`
	InstanceID  string    `json:"instance_id"`
	AgentName   string    `json:"agent_name"`
	Role        string    `json:"role"`
	ModelID     string    `json:"model_config_id,omitempty"`
	BlockID     string    `json:"block_id,omitempty"`
	Phase       string    `json:"phase"` // starting | thinking | tool_call | competing | completed | error
	Step        int       `json:"step,omitempty"`
	MaxSteps    int       `json:"max_steps,omitempty"`
	CurrentTool string    `json:"current_tool,omitempty"`
	Message     string    `json:"message,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type runTracker struct {
	mu   sync.RWMutex
	runs map[string]ActiveAgentRun // keyed by RunID
}

func newRunTracker() *runTracker {
	return &runTracker{
		runs: make(map[string]ActiveAgentRun),
	}
}

func (rt *runTracker) start(run ActiveAgentRun) ActiveAgentRun {
	now := time.Now().UTC()
	if run.StartedAt.IsZero() {
		run.StartedAt = now
	}
	run.UpdatedAt = now
	rt.mu.Lock()
	rt.runs[run.RunID] = run
	rt.mu.Unlock()
	return run
}

func (rt *runTracker) update(runID string, fn func(*ActiveAgentRun)) (ActiveAgentRun, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	r, ok := rt.runs[runID]
	if !ok {
		return ActiveAgentRun{}, false
	}
	fn(&r)
	r.UpdatedAt = time.Now().UTC()
	rt.runs[runID] = r
	return r, true
}

func (rt *runTracker) finish(runID string) (ActiveAgentRun, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	r, ok := rt.runs[runID]
	if !ok {
		return ActiveAgentRun{}, false
	}
	delete(rt.runs, runID)
	r.UpdatedAt = time.Now().UTC()
	return r, true
}

func (rt *runTracker) hasInstance(instanceID string) bool {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	for _, r := range rt.runs {
		if r.InstanceID == instanceID {
			return true
		}
	}
	return false
}

func (rt *runTracker) list(docID string) []ActiveAgentRun {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make([]ActiveAgentRun, 0, len(rt.runs))
	for _, r := range rt.runs {
		if docID == "" || r.DocID == docID {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b ActiveAgentRun) int {
		if !a.StartedAt.Equal(b.StartedAt) {
			if a.StartedAt.Before(b.StartedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.RunID, b.RunID)
	})
	return out
}
