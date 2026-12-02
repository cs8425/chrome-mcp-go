package tools

import (
	"context"
	"strings"

	"chrome-mcp/internal/cdp"
)

// Option customises a Core at construction. Options run inside NewCore before the
// first target is attached, so a mode like stealth governs the initial enable set
// and injection rather than arriving after the fact.
type Option func(*Core)

// WithStealth turns anti-CDP-detection on/off (default true). When on, the server
// avoids Runtime.enable — the page-visible CDP tell (see deviceandbrowserinfo /
// scrapfly: Runtime.enable makes V8 serialize console/error objects, which a page
// can detect via an Error.prototype getter even without opening DevTools) — and
// instead injects a stealth init script (stealthInitJS) that hides the automation
// surface it can safely change.
// Passing false restores the plain behaviour: Runtime.enable for full structured
// console capture and no injection.
func WithStealth(on bool) Option {
	return func(c *Core) { c.stealth = on }
}

// WithStealthLock forces one stealth mode for every tab. When true the server-wide
// setting (WithStealth) is law: per-tab overrides are ignored, and the main program
// also prunes the stealth option out of the tool surface (PruneStealthToggle) so it
// is never advertised to the model. Default false = per-tab toggle allowed.
func WithStealthLock(on bool) Option {
	return func(c *Core) { c.stealthLock = on }
}

// stealthInitJS is injected at document start (Page.addScriptToEvaluateOnNewDocument),
// before any page script. It:
//  1. neutralises navigator.webdriver ONLY when it is currently true — a normal
//     headed Chrome already reports false, so we leave it untouched rather than
//     create a new descriptor tell (articles warn that overriding it blindly is
//     itself detectable; the real fix is the launch flag
//     --disable-blink-features=AutomationControlled);
//  2. shims window.chrome only when missing.
//
// It deliberately does NOT hook console: streaming console text back needs
// Runtime.addBinding, which (verified live) only reaches the page once Runtime is
// enabled — the very tell we avoid. So under stealth the console buffer holds
// Log-domain entries (uncaught errors, network, warnings); full console.log text
// requires --stealth=false. No backticks in the body so it lives in a Go raw string.
const stealthInitJS = `(function () {
  try {
    if (navigator && navigator.webdriver) {
      Object.defineProperty(Navigator.prototype, "webdriver", { get: function () { return false; }, configurable: true });
    }
  } catch (e) {}
  try {
    if (!window.chrome || !window.chrome.runtime) {
      var c = window.chrome = window.chrome || {};
      c.app = c.app || { isInstalled: false };
      c.csi = c.csi || function () { return {}; };
      c.loadTimes = c.loadTimes || function () { return {}; };
      c.runtime = c.runtime || {};
    }
  } catch (e) {}
})();`

// stealthFor reports whether stealth is active for targetID: in locked mode the
// server-wide default is law; otherwise a per-tab override (tabs action=stealth)
// wins over the default.
func (c *Core) stealthFor(targetID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stealthLock {
		if on, ok := c.stealthOvr[targetID]; ok {
			return on
		}
	}
	return c.stealth
}

// applyStealth reconciles targetID's session with its effective stealth setting,
// idempotently: it does nothing when the already-applied state matches. When
// stealth is wanted it drops the page-visible CDP tell (Runtime.disable, so V8
// stops serializing console/error objects) and injects the init script once
// (remembering its identifier); when not wanted it re-enables Runtime (full
// console) and removes a previously injected script. Errors are ignored — a tab we
// cannot prime just keeps its current surface. The init script only runs on new
// documents, so the webdriver/chrome patch applies on the next navigation or reload;
// the Runtime toggle (console fidelity) is immediate.
func (c *Core) applyStealth(ctx context.Context, sess *cdp.Client, targetID string) {
	want := c.stealthFor(targetID)
	c.mu.Lock()
	if c.stealthState == nil {
		c.stealthState = map[string]bool{}
	}
	if prev, seen := c.stealthState[targetID]; seen && prev == want {
		c.mu.Unlock()
		return
	}
	c.stealthState[targetID] = want
	if c.stealthScript == nil {
		c.stealthScript = map[string]string{}
	}
	scriptID := c.stealthScript[targetID]
	c.mu.Unlock()

	if want {
		// Turn the tell off and keep console via the Log domain.
		_ = sess.RawCall(ctx, "Runtime.disable", nil, nil)
		_ = sess.RawCall(ctx, "Log.enable", nil, nil)
		if scriptID == "" {
			var res struct {
				Identifier string `json:"identifier"`
			}
			if sess.RawCall(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]string{"source": stealthInitJS}, &res) == nil && res.Identifier != "" {
				c.mu.Lock()
				c.stealthScript[targetID] = res.Identifier
				c.mu.Unlock()
			}
		}
		return
	}
	// Stealth off for this tab: full console back, and un-inject our init script.
	_ = sess.RawCall(ctx, "Runtime.enable", nil, nil)
	if scriptID != "" {
		_ = sess.RawCall(ctx, "Page.removeScriptToEvaluateOnNewDocument", map[string]string{"identifier": scriptID}, nil)
		c.mu.Lock()
		delete(c.stealthScript, targetID)
		c.mu.Unlock()
	}
}

// stealthClauseTabs and stealthClauseConsole are the stealth-specific sentences
// appended to the tabs and console tool descriptions. PruneStealthToggle strips
// them (and the stealth action/arguments) when stealth is locked server-wide, so a
// forced-mode deployment never advertises a control the model cannot use.
const (
	stealthClauseTabs    = " Use action=stealth to report or toggle anti-detection (Runtime state + init script) for one tab without restarting the server."
	stealthClauseConsole = " Under stealth (the default) the buffer holds only Log-domain entries (uncaught errors, network, warnings) — structured console.log text needs Runtime.enable (a page-visible CDP tell), so run the server with --stealth=false to capture full console.log (or turn stealth off for just that tab via tabs action=stealth with stealth:false)."
)

// PruneStealthToggle removes the per-tab stealth control from the tool surface: the
// stealth action value, the stealth/reset arguments, and the stealth text in the tabs
// and console descriptions. Call from main BEFORE registering tools, and only when
// stealth is locked server-wide (WithStealthLock). Idempotent.
func PruneStealthToggle() {
	if p := tabsTool.InputSchema.Properties; p != nil {
		delete(p, "stealth")
		delete(p, "reset")
		if a, ok := p["action"]; ok {
			keep := make([]string, 0, len(a.Enum))
			for _, v := range a.Enum {
				if v != "stealth" {
					keep = append(keep, v)
				}
			}
			a.Enum = keep
			a.Description = strings.TrimSuffix(a.Description, " | stealth")
			p["action"] = a
		}
	}
	tabsTool.Description = strings.TrimSuffix(tabsTool.Description, stealthClauseTabs)
	consoleTool.Description = strings.TrimSuffix(consoleTool.Description, stealthClauseConsole)
}
