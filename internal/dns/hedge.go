package dns

import (
	"context"
	"errors"
	"time"

	mdns "github.com/miekg/dns"
)

const (
	// Hedged requests: if the best upstream has not answered within
	// clamp(1.5 x its EWMA, hedgeMinDelay, hedgeMaxDelay), the runner-up is queried too
	// and the first good answer wins.
	hedgeMinDelay = 150 * time.Millisecond
	hedgeMaxDelay = 600 * time.Millisecond
	// maxHedgesInFlight bounds hedge attempts across all queries, so a burst of slow
	// lookups cannot double upstream load without limit. Per query at most two
	// attempts are ever in flight.
	maxHedgesInFlight = 16
	// exploreEvery: one query in exploreEvery goes to the runner-up first (the best
	// upstream is still the hedge), so a fast upstream demoted by one tail sample is
	// re-measured instead of being shunned forever.
	exploreEvery = 32
)

type attemptResult struct {
	u     *upstreamClient
	slot  int
	resp  *mdns.Msg
	rtt   time.Duration
	err   error
	start time.Time
}

// hedgeDelay is how long to wait on u before hedging to the next upstream.
func hedgeDelay(u *upstreamClient) time.Duration {
	snap := u.snapshot()
	if snap.samples == 0 {
		return hedgeMaxDelay
	}
	return min(max(snap.ewmaRTT*3/2, hedgeMinDelay), hedgeMaxDelay)
}

func (s upstreamSnapshot) cooling(now time.Time) bool {
	return !s.cooldownUntil.IsZero() && now.Before(s.cooldownUntil)
}

// exchange resolves req through the ranked pool. Failures (errors, SERVFAIL,
// REFUSED) fall through to the next upstream at once; with hedging enabled a slow
// (not failed) best upstream is raced against the runner-up.
func (p *upstreamPool) exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, string, time.Duration, error) {
	if len(p.upstreams) == 0 {
		return nil, "", 0, ErrNoUpstreams
	}
	parent := ctx
	now := time.Now()
	cands := p.ordered(now)
	delay := hedgeMaxDelay
	var explored *upstreamClient
	if p.hedge && len(cands) > 1 {
		delay = hedgeDelay(cands[0])
		if p.calls.Add(1)%exploreEvery == 0 && !cands[1].snapshot().cooling(now) &&
			cands[0].isEncrypted() == cands[1].isEncrypted() {
			cands[0], cands[1] = cands[1], cands[0]
			explored = cands[0]
		}
	}

	ctx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()
	results := make(chan attemptResult, len(cands))
	running := make(map[int]attemptResult, 2) // slot -> launch info for in-flight attempts
	next := 0
	launch := func(hedged bool) {
		u, slot := cands[next], next
		attemptCtx, cancel := withAttemptBudget(ctx, len(cands)-next)
		next++
		start := time.Now()
		running[slot] = attemptResult{u: u, slot: slot, start: start}
		q := req.Copy() // Pack mutates OPT; concurrent attempts need private copies
		go func() {
			defer cancel()
			if hedged {
				defer p.hedges.Add(-1)
			}
			resp, rtt, err := u.exchange(attemptCtx, q)
			results <- attemptResult{u: u, slot: slot, resp: resp, rtt: rtt, err: err, start: start}
		}()
	}

	var (
		lastErr  error
		lastResp *mdns.Msg
		lastUp   string
		lastRTT  time.Duration
		timer    *time.Timer
		timerC   <-chan time.Time
	)
	armHedge := func(d time.Duration) {
		if !p.hedge || next >= len(cands) || len(running) != 1 {
			return
		}
		if timer == nil {
			timer = time.NewTimer(d)
		} else {
			timer.Reset(d)
		}
		timerC = timer.C
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	launch(false)
	armHedge(delay)
	for len(running) > 0 {
		select {
		case <-timerC:
			timerC = nil
			// Never hedge from encrypted to plaintext: plaintext is a failure fallback only.
			if next >= len(cands) || ctx.Err() != nil || cands[next].snapshot().cooling(time.Now()) ||
				(cands[0].isEncrypted() && !cands[next].isEncrypted()) {
				continue
			}
			if p.hedges.Add(1) > maxHedgesInFlight {
				p.hedges.Add(-1)
				continue
			}
			launch(true)
		case r := <-results:
			delete(running, r.slot)
			now := time.Now()
			u := r.u
			failed := false
			switch {
			case r.err != nil:
				if parent.Err() == nil || errors.Is(r.err, context.DeadlineExceeded) {
					u.recordFailure(now)
				}
				if u.scheme == "https" && errors.Is(r.err, context.DeadlineExceeded) {
					u.dropTransport()
				}
				lastErr = r.err
				failed = true
			case r.resp.Rcode == mdns.RcodeServerFailure || r.resp.Rcode == mdns.RcodeRefused:
				u.recordFailure(now)
				lastResp, lastUp, lastRTT = r.resp, u.raw, r.rtt
				failed = true
			}
			if failed {
				if len(running) == 0 && next < len(cands) && ctx.Err() == nil {
					launch(false)
					timerC = nil
					armHedge(hedgeDelay(cands[next-1]))
				}
				continue
			}
			u.recordSuccess(r.rtt, now)
			if u == explored {
				u.lowerEWMA(r.rtt) // a fresh probe outweighs the stale history that demoted it
			}
			// Losers are cancelled; their elapsed time is a lower bound on their RTT,
			// so a stalled best upstream gets demoted instead of hedged forever.
			for _, l := range running {
				l.u.recordCensored(now.Sub(l.start))
			}
			return r.resp, u.raw, r.rtt, nil
		}
	}
	if lastResp != nil {
		return lastResp, lastUp, lastRTT, nil
	}
	if lastErr != nil {
		return nil, "", 0, lastErr
	}
	if err := parent.Err(); err != nil {
		return nil, "", 0, err
	}
	return nil, "", 0, ErrNoUpstreams
}

// recordCensored folds in a lower bound on u's RTT (an attempt cancelled after
// elapsed because another upstream answered first). It only ever raises the EWMA.
func (u *upstreamClient) recordCensored(elapsed time.Duration) {
	u.mu.Lock()
	if u.samples > 0 && elapsed > u.ewmaRTT {
		u.ewmaRTT = time.Duration(ewmaAlpha*float64(elapsed) + (1-ewmaAlpha)*float64(u.ewmaRTT))
	}
	u.mu.Unlock()
}

// lowerEWMA resets u's EWMA to rtt when that is lower (exploration probe result).
func (u *upstreamClient) lowerEWMA(rtt time.Duration) {
	u.mu.Lock()
	if rtt < u.ewmaRTT {
		u.ewmaRTT = rtt
	}
	u.mu.Unlock()
}
