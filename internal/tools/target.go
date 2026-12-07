package tools

import "sync"

// targetState holds ALL per-tab (per-targetID) state in one place. The point of
// this struct is lifecycle safety: Core keeps a single map[string]*targetState
// and the only cleanup is Core.forget(id), which drops the whole struct. A new
// per-tab feature just adds a field here — it is freed automatically and can
// never be forgotten in a cleanup list (the recurring console/network-buffer bug).
//
// Locking (IMPORTANT — read-loop safety): CDP events are dispatched on the
// connection's read-loop goroutine. Capture appends therefore lock ONLY the
// per-target buffer mutex below (csMu / ntMu), never Core.mu: Core.mu is held
// across CDP round-trips by tools, so a capture callback taking it could block
// the read loop that must deliver that round-trip's reply — deadlock. The
// structural fields (session, subs, stealth, cap* ) are guarded by Core.mu and
// touched only off the hot path (attach / select / close / read).
type targetState struct {
	// --- structural: guarded by Core.mu ---
	session     string   // attached sessionId ("" = not attached)
	capConsole  bool     // console capture already running (claim flag)
	capNetwork  bool     // network capture already running (claim flag)
	consoleSubs []func() // unsubscribes, invoked once on forget
	networkSubs []func() // unsubscribes, invoked once on forget
	stealthOvr  bool     // per-tab stealth override value (valid iff hasOvr)
	hasOvr      bool     // a per-tab stealth override is set
	stealthOn   bool     // last effective stealth applied (idempotent reconcile)
	hasApplied  bool     // stealthOn is meaningful (applyStealth has run once)
	scriptID    string   // injected init-script identifier ("" = none)

	// --- console buffer: guarded by csMu (never Core.mu) ---
	csMu      sync.Mutex
	consoleLn []string

	// --- network buffer: guarded by ntMu (never Core.mu) ---
	ntMu    sync.Mutex
	netRecs []*netRec
}

// ---------- console buffer (own lock; safe on the read loop) ----------

func (t *targetState) appendConsole(line string) {
	t.csMu.Lock()
	t.consoleLn = append(t.consoleLn, line)
	if n := len(t.consoleLn); n > maxConsoleLines {
		t.consoleLn = t.consoleLn[n-maxConsoleLines:]
	}
	t.csMu.Unlock()
}

// copyConsole returns a snapshot of the buffered lines.
func (t *targetState) copyConsole() []string {
	t.csMu.Lock()
	defer t.csMu.Unlock()
	return append([]string{}, t.consoleLn...)
}

// clearConsole empties the buffer (the target itself stays captured).
func (t *targetState) clearConsole() {
	t.csMu.Lock()
	t.consoleLn = nil
	t.csMu.Unlock()
}

// ---------- network buffer (own lock; safe on the read loop) ----------

func (t *targetState) appendNet(r *netRec) {
	t.ntMu.Lock()
	t.netRecs = append(t.netRecs, r)
	if n := len(t.netRecs); n > maxNetRecords {
		t.netRecs = t.netRecs[n-maxNetRecords:]
	}
	t.ntMu.Unlock()
}

// findNet returns the record with the given request id (most recent match).
// The caller must hold ntMu.
func (t *targetState) findNet(id string) *netRec {
	for i := len(t.netRecs) - 1; i >= 0; i-- {
		if t.netRecs[i].ID == id {
			return t.netRecs[i]
		}
	}
	return nil
}

// copyNet returns a snapshot of the captured records.
func (t *targetState) copyNet() []*netRec {
	t.ntMu.Lock()
	defer t.ntMu.Unlock()
	return append([]*netRec{}, t.netRecs...)
}

// clearNet empties the buffer.
func (t *targetState) clearNet() {
	t.ntMu.Lock()
	t.netRecs = nil
	t.ntMu.Unlock()
}

// ---------- Core registry (map structure guarded by Core.mu) ----------

// target returns the state for id, creating it if absent.
func (c *Core) target(id string) *targetState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.targetLocked(id)
}

// targetLocked is target() for callers that already hold Core.mu.
func (c *Core) targetLocked(id string) *targetState {
	ts := c.targets[id]
	if ts == nil {
		ts = &targetState{}
		c.targets[id] = ts
	}
	return ts
}

// lookup returns the state for id if one exists (no creation — for read paths).
func (c *Core) lookup(id string) (*targetState, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ts, ok := c.targets[id]
	return ts, ok
}

// capturing reports whether id's console capture is already running (so
// captureTarget can skip re-priming an already-captured tab).
func (c *Core) capturing(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ts := c.targets[id]
	return ts != nil && ts.capConsole
}

// markStealthOff records that stealth is no longer effective for id (e.g. a raw
// Runtime.enable re-opened the page-visible tell), so the next applyStealth sees
// a mismatch and reconciles again. No-op if the tab has no state.
func (c *Core) markStealthOff(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ts := c.targets[id]; ts != nil {
		ts.stealthOn = false
		ts.hasApplied = true
	}
}

// forget removes ALL per-tab state for id and releases its capture
// subscriptions. This is the SINGLE cleanup point for a tab: dropping the
// targetState struct frees every field it owns (session, buffers, stealth), so
// adding a new per-tab field never requires touching this function. Safe to call
// for an unknown/already-gone id. Must NOT be called while holding Core.mu.
func (c *Core) forget(id string) {
	c.mu.Lock()
	ts := c.targets[id]
	if ts == nil {
		c.mu.Unlock()
		return
	}
	delete(c.targets, id)
	cu, nu := ts.consoleSubs, ts.networkSubs
	ts.consoleSubs, ts.networkSubs = nil, nil // read under mu; a capture-start can no longer reach this ts
	c.mu.Unlock()
	// Unsubscribe outside the lock (the read-loop callbacks must not deadlock on
	// Core.mu). Buffers/session/stealth die with the struct — nothing else to do.
	for _, u := range cu {
		u()
	}
	for _, u := range nu {
		u()
	}
}
