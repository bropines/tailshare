package daemon

import "github.com/bropines/tailshare/ipc"

// SyncStatus provides the local host with the current path-free sync states.
// No IPC listener or client certificate is required inside the host process.
func (s *Service) SyncStatus() []ipc.Job {
	rows := make([]ipc.Job, 0, len(s.sync.tasks))
	for _, t := range s.sync.tasks {
		if j, ok := s.jobs.Get("sync-" + t.plan.ID); ok {
			rows = append(rows, j)
		}
	}
	return rows
}
