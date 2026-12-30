package routes

import (
	"context"
	"errors"
	"net"
	"time"
)

// An extra attempt races only connection setup. The SDK performs its normal
// authenticated handshake on the single connection returned by Dial.
func (s *Selector) race(ctx context.Context) (net.Conn, error) {
	tried := make(map[*route]bool)
	for len(tried) < len(s.paths) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		winner, err := s.raceWave(ctx, tried)
		if err != nil {
			return nil, err
		}
		if winner == nil {
			break
		}
		// A network may have been withdrawn while the losing dial unwound.
		if !winner.retired.Load() {
			return winner, nil
		}
		winner.Close()
	}
	return nil, net.ErrClosed
}

type dialResult struct {
	conn *connection
	err  error
}

// All adapters must honor cancellation. Join them before returning so an
// authorization error on either path can veto an otherwise successful dial.
func (s *Selector) raceWave(ctx context.Context, tried map[*route]bool) (*connection, error) {
	group, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan dialResult, 2)
	active := 0
	start := func(speculative bool) bool {
		if group.Err() != nil {
			return false
		}
		attempt, cancel := context.WithTimeout(group, pathTimeout)
		c := s.claim(tried, cancel, speculative)
		if c == nil {
			cancel()
			return false
		}
		tried[c.r] = true
		active++
		go func() {
			conn, err := c.connect(group, attempt, cancel)
			results <- dialResult{conn, err}
		}()
		return true
	}
	if !start(false) {
		return nil, ctx.Err()
	}
	timer := time.NewTimer(s.raceDelay)
	defer timer.Stop()
	var tick <-chan time.Time = timer.C
	var winner *connection
	var fatal, last error
	for active > 0 {
		select {
		case <-tick:
			tick = nil
			start(true)
		case result := <-results:
			active--
			switch {
			case result.err == nil:
				if winner == nil && fatal == nil {
					winner = result.conn
					stop()
				} else {
					result.conn.Close()
				}
			case networkError(result.err):
				last = result.err
			case group.Err() != nil && errors.Is(result.err, context.Canceled) && !policyError(result.err):
				// The winner stopped this attempt.
			default:
				fatal = result.err
				stop()
			}
			if group.Err() != nil {
				tick = nil
				continue
			}
			if active == 0 && start(false) {
				timer.Reset(s.raceDelay)
				tick = timer.C
			} else if active == 1 {
				// Replace a failed racer immediately while the other dial is still pending.
				start(true)
			}
		}
	}
	if ctx.Err() != nil {
		fatal = ctx.Err()
	}
	if fatal != nil {
		if winner != nil {
			winner.Close()
		}
		return nil, fatal
	}
	if winner == nil {
		return nil, last
	}
	return winner, nil
}
