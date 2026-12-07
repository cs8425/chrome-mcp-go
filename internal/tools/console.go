package tools

// The dev pack (cont.): console. The tab's console.log/warn/error output and
// uncaught exceptions are captured as CDP events and buffered per target; the
// `console` tool reads or clears that buffer.

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"chrome-mcp/internal/cdp"
	"mcptransport"
)

const maxConsoleLines = 500

// startConsoleCapture subscribes a tab's session to console/exception/log events,
// buffering formatted lines under targetID. Subscriptions are per-target and live
// for the tab's whole life, so a tab keeps capturing even when it is not the
// current tab; re-selecting an already-captured tab is a no-op (no duplicate
// entries, no repeated Log replay).
func (c *Core) startConsoleCapture(ctx context.Context, page *cdp.Client, targetID string) {
	ts := c.target(targetID)
	if !c.claimConsole(ts) {
		return
	}
	var unsubs []func()

	unsubs = append(unsubs, page.Subscribe("Runtime.consoleAPICalled", func(params json.RawMessage) {
		var e struct {
			Type string `json:"type"`
			Args []struct {
				Type        string          `json:"type"`
				Subtype     string          `json:"subtype"`
				Value       json.RawMessage `json:"value"`
				Description string          `json:"description"`
			} `json:"args"`
		}
		if json.Unmarshal(params, &e) != nil {
			return
		}
		parts := make([]string, 0, len(e.Args))
		for _, a := range e.Args {
			switch {
			case len(a.Value) > 0:
				parts = append(parts, string(a.Value))
			case a.Description != "":
				parts = append(parts, a.Description)
			default:
				parts = append(parts, a.Type)
			}
		}
		ts.appendConsole("[" + e.Type + "] " + strings.Join(parts, " "))
	}))

	unsubs = append(unsubs, page.Subscribe("Runtime.exceptionThrown", func(params json.RawMessage) {
		var e struct {
			ExceptionDetails struct {
				Text      string `json:"text"`
				Exception struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(params, &e) != nil {
			return
		}
		msg := e.ExceptionDetails.Text
		if e.ExceptionDetails.Exception.Description != "" {
			msg = e.ExceptionDetails.Exception.Description
		}
		ts.appendConsole("[exception] " + msg)
	}))

	unsubs = append(unsubs, page.Subscribe("Log.entryAdded", func(params json.RawMessage) {
		var e struct {
			Entry struct {
				Level  string `json:"level"`
				Source string `json:"source"`
				Text   string `json:"text"`
			} `json:"entry"`
		}
		if json.Unmarshal(params, &e) != nil {
			return
		}
		ts.appendConsole("[" + e.Entry.Level + "] " + e.Entry.Text)
	}))

	// Install the per-target subscriptions (kept until the tab closes).
	c.mu.Lock()
	ts.consoleSubs = unsubs
	c.mu.Unlock()

	// Enable after subscribing so Log's replay of past entries is captured. When
	// stealth is active for this tab we don't call Runtime.enable (the page-visible
	// CDP tell): its console buffer holds only Log-domain entries (uncaught errors,
	// network, warnings); full console.log needs stealth off (--stealth=false or
	// tabs action=stealth stealth:false). applyStealth owns the per-tab enable.
	if !c.stealthFor(targetID) {
		_ = page.RawCall(ctx, "Runtime.enable", nil, nil)
	}
	_ = page.RawCall(ctx, "Log.enable", nil, nil)
}

// claimConsole reserves ts for console capture, returning true only for the first
// caller. A caller that gets false must not subscribe (capture is already active).
func (c *Core) claimConsole(ts *targetState) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ts.capConsole {
		return false
	}
	ts.capConsole = true // reserved; the real subs are stored once subscribed
	return true
}

var consoleTool = &mcptransport.Tool{
	Name:        "console",
	Description: "Read buffered console messages and uncaught exceptions for a tab (default the current tab; pass targetId to read another without switching). Every tab is captured continuously, so switching tabs never loses console output. Narrow with level (log|info|warning|error|debug) or grep (regex); clear empties the buffer. Under stealth (the default) the buffer holds only Log-domain entries (uncaught errors, network, warnings) — structured console.log text needs Runtime.enable (a page-visible CDP tell), so run the server with --stealth=false to capture full console.log (or turn stealth off for just that tab via tabs action=stealth with stealth:false).",
	InputSchema: mcptransport.Schema{
		Type: mcptransport.TypeObject,
		Properties: map[string]mcptransport.Schema{
			"action":   {Type: mcptransport.TypeString, Description: "list (default) | clear", Enum: []string{"list", "clear"}},
			"targetId": {Type: mcptransport.TypeString, Description: "read (and start capturing) this specific tab by id; defaults to the current tab — inspect several tabs without switching current"},
			"level":    {Type: mcptransport.TypeString, Description: "only these levels: debug|log|info|warn|error"},
			"grep":     {Type: mcptransport.TypeString, Description: "only lines matching this regex"},
			"limit":    {Type: mcptransport.TypeNumber, Description: "most recent N matching lines"},
		},
	},
}

func (c *Core) console(ctx context.Context, call *mcptransport.Call) (*mcptransport.ToolResult, error) {
	var a struct {
		Action   string `json:"action"`
		TargetID string `json:"targetId"`
		Level    string `json:"level"`
		Grep     string `json:"grep"`
		Limit    int    `json:"limit"`
	}
	if err := json.Unmarshal(call.Arguments, &a); err != nil {
		return mcptransport.ResultError("bad arguments: " + err.Error()), nil
	}
	// Read a specific tab by id (default: current). Naming a tab also starts its
	// capture (idempotent, without making it current) so multi-tab reads need no
	// current-tab switching — and no select/read race.
	target := a.TargetID
	if target == "" {
		target = c.currentTargetID()
	} else {
		c.captureTarget(ctx, target)
	}

	ts, ok := c.lookup(target)
	if a.Action == "clear" {
		if ok {
			ts.clearConsole()
		}
		return mcptransport.ResultText("console cleared"), nil
	}

	var lines []string
	if ok {
		lines = ts.copyConsole()
	}

	var re *regexp.Regexp
	if a.Grep != "" {
		var err error
		if re, err = regexp.Compile(a.Grep); err != nil {
			return mcptransport.ResultError("bad grep: " + err.Error()), nil
		}
	}
	var out []string
	for _, ln := range lines {
		if a.Level != "" && !strings.Contains(ln, "["+a.Level+"]") {
			continue
		}
		if re != nil && !re.MatchString(ln) {
			continue
		}
		out = append(out, ln)
	}
	if a.Limit > 0 && len(out) > a.Limit {
		out = out[len(out)-a.Limit:]
	}
	if len(out) == 0 {
		return mcptransport.ResultText("(no console messages)"), nil
	}
	return mcptransport.ResultText(c.cap(strings.Join(out, "\n"), 0)), nil
}
