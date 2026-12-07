package tools

// The dev pack (cont.): raw_call. The escape hatch — send any raw Chrome
// DevTools Protocol method. On by default in the dev pack; a policy can drop
// the whole dev pack if this is too permissive.

import (
	"context"
	"encoding/json"
	"strings"

	"mcptransport"
)

var cdpCallTool = &mcptransport.Tool{
	Name:        "raw_call",
	Description: "Escape hatch: call any raw Chrome DevTools Protocol method. params is the method's JSON arguments object (optional). Set browser=true to send at the browser endpoint instead of the current tab's session. Returns the raw result JSON (truncated). Stealth: a session call to Runtime.enable re-introduces the page-visible CDP tell — forbidden when stealth is locked server-wide, warned when stealth is on for the tab.",
	InputSchema: mcptransport.Schema{
		Type: mcptransport.TypeObject,
		Properties: map[string]mcptransport.Schema{
			"method":  {Type: mcptransport.TypeString, Description: "CDP method name, e.g. Runtime.evaluate or Page.getLayoutMetrics"},
			"params":  {Type: mcptransport.TypeObject, Description: "method parameters object (optional)"},
			"browser": {Type: mcptransport.TypeBoolean, Description: "call on the browser endpoint (no session) instead of the current tab"},
		},
		Required: []string{"method"},
	},
}

func (c *Core) cdpCall(ctx context.Context, call *mcptransport.Call) (*mcptransport.ToolResult, error) {
	var a struct {
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
		Browser bool            `json:"browser"`
	}
	if err := json.Unmarshal(call.Arguments, &a); err != nil {
		return mcptransport.ResultError("bad arguments: " + err.Error()), nil
	}
	if a.Method == "" {
		return mcptransport.ResultError("raw_call needs method"), nil
	}
	// Stealth guard: Runtime.enable on a page session re-opens the page-visible
	// V8 serialization tell — detectable beyond the debugger attach that
	// isAutomatedWithCDP already flags. CDP method dispatch is case-sensitive, so
	// only the exact "Runtime.enable" can actually flip it; a mis-cased name just
	// errors at CDP. We match case/whitespace-insensitively anyway so a locked
	// deployment rejects the intent with a clear message rather than Chrome's
	// "method not found". Under a stealth lock it is forbidden; otherwise, if this
	// tab is currently stealthed, the call is allowed (toggling is permitted) but we
	// reflect the degrade in state and warn — only once it actually succeeds.
	enableRuntime := !a.Browser && strings.EqualFold(strings.TrimSpace(a.Method), "Runtime.enable")
	if enableRuntime && c.stealthLock && c.stealth {
		return mcptransport.ResultError("Runtime.enable is forbidden: stealth is locked server-wide (it would re-introduce the page-visible CDP tell)"), nil
	}
	warnDegrade := false
	var degradeTarget string
	if enableRuntime {
		c.mu.Lock()
		degradeTarget = c.targetID
		c.mu.Unlock()
		warnDegrade = c.stealthFor(degradeTarget)
	}
	var params any
	if len(a.Params) > 0 {
		var m map[string]any
		if err := json.Unmarshal(a.Params, &m); err != nil {
			return mcptransport.ResultError("params must be an object: " + err.Error()), nil
		}
		params = m
	}
	var res json.RawMessage
	var err error
	if a.Browser {
		err = c.browser.Load().RawCall(ctx, a.Method, params, &res)
	} else {
		err = c.page().RawCall(ctx, a.Method, params, &res)
	}
	if err != nil {
		return mcptransport.ResultError(err.Error()), nil
	}
	body := "{}"
	if len(res) > 0 && string(res) != "{}" {
		body = string(normalizeJSON(res))
	}
	if warnDegrade {
		c.markStealthOff(degradeTarget)
		body += "\nWARNING: Runtime.enable re-opened the page-visible CDP tell; this tab is now detectable beyond the debugger attach (stealth is off for it until re-toggled)."
	}
	return mcptransport.ResultText(c.cap(body, 0)), nil
}
