package ipc

import (
	"sort"
	"strings"
)

// ValidOperation reports whether an idempotency key is exactly 16 bytes
// encoded as lowercase hex. Generate a fresh random key per user action.
func ValidOperation(s string) bool {
	return len(s) == 32 && strings.Trim(s, "0123456789abcdef") == ""
}

// SessionInfo describes one authenticated session. It never grants access.
// Call session.info only after a jobs.snapshot advertises sessionInfo.
type SessionInfo struct {
	Version           int      `json:"version"`
	Role              string   `json:"role"`
	Methods           []string `json:"methods"`
	MaxLine           int      `json:"maxLine"`
	MaxActive         int      `json:"maxActive"`
	MaxJobs           int      `json:"maxJobs,omitempty"`
	IdempotentEnqueue bool     `json:"idempotentEnqueue,omitempty"`
}

func (s *session) info() SessionInfo {
	v := SessionInfo{Version: Version, Role: s.SessionRole, MaxLine: MaxLine, MaxActive: s.MaxActive, Methods: []string{"cancel", "session.info"}, IdempotentEnqueue: s.EnqueueOnce != nil}
	if s.Jobs != nil {
		v.Methods = append(v.Methods, "jobs.snapshot", "jobs.watch", "job.get")
		v.MaxJobs = MaxJobs
	}
	if s.State {
		v.Methods = append(v.Methods, "state.snapshot", "state.watch")
	}
	if s.Engine != nil {
		v.Methods = append(v.Methods, "storage")
		if len(s.Peers) > 0 {
			v.Methods = append(v.Methods, "peer.capabilities")
		}
	}
	if s.Resources != nil {
		v.Methods = append(v.Methods, "resources")
	}
	if s.Diagnostics != nil {
		v.Methods = append(v.Methods, "diagnostics")
	}
	if len(s.Peers) > 0 {
		for verb := range s.Host {
			v.Methods = append(v.Methods, "host."+verb)
		}
	}
	sort.Strings(v.Methods)
	return v
}
