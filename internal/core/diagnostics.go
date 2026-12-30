package core

import "time"

// TransferDiagnostics contains sender-local measurements of acknowledged
// file blocks. Durations are cumulative across workers and can overlap.
// Elapsed covers the block phase only, excluding consent and final commit.
// There are no file paths, peer identifiers or remote measurements.
type TransferDiagnostics struct {
	Blocks, BusyReplies int
	Elapsed             time.Duration
	// WindowWait measures the dispatch loop waiting for a peer window.
	// Queue includes local buffer, hash and upload admission.
	WindowWait, Queue time.Duration
	// Read measures source reads and Hash measures ordered fast-file SHA.
	// Prepare includes file checks and combined read/hash on legacy paths.
	// Encode includes any reads made by compression. Copy is memory input.
	Read, Hash, Prepare, Encode, Copy time.Duration
	// Pacing measures deliberate delay under BytesPerSecond.
	// RetryCost includes prior unsuccessful attempts and retry backoff.
	Pacing, RetryCost time.Duration
	// Setup includes dialing, TLS, local policy checks and request setup.
	// Write excludes measured input reads and pacing. Response includes
	// round-trip delay and peer work remaining after the last write.
	Setup, Write, Response time.Duration
}

func (d *TransferDiagnostics) record(t blockTiming) {
	d.Blocks++
	d.BusyReplies += t.busy
	d.Queue += t.queue
	d.Read += t.read
	d.Hash += t.hash
	d.Prepare += max(0, t.prepare-t.serial)
	d.Copy += t.copy
	d.Encode += t.encode
	d.Pacing += t.pace
	d.RetryCost += t.retryCost
	d.Setup += max(0, t.exchange-t.encode-t.write-t.ack)
	d.Write += max(0, t.write-(t.local-t.encode))
	d.Response += t.ack
}

// DominantStage reports the largest cumulative measured stage, or "" if
// no samples exist. A stage is a profiling hint, not a diagnosis of the
// peer's disk or the network. WindowWait is excluded as it overlaps work.
func (d TransferDiagnostics) DominantStage() string {
	var name string
	var longest time.Duration
	for _, stage := range [...]struct {
		name string
		cost time.Duration
	}{
		{"queue", d.Queue}, {"read", d.Read}, {"hash", d.Hash},
		{"prepare", d.Prepare}, {"encode", d.Encode}, {"copy", d.Copy},
		{"pacing", d.Pacing}, {"retry", d.RetryCost}, {"setup", d.Setup},
		{"write", d.Write}, {"response", d.Response},
	} {
		if stage.cost > longest {
			name, longest = stage.name, stage.cost
		}
	}
	return name
}
