package main

// Config loading for chrome-mcp. Precedence (lowest -> highest):
//   built-in defaults < JSON config file < environment (CDPMCP_*) < CLI flags.
// The config file collapses the growing set of flags into one document and adds
// per-pack toggles. Stdlib only — no external config dependency.

import (
	"encoding/json"
	"flag"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Packs selects which tool packs to register. core+browse are the default
// surface; perf stays off unless explicitly enabled.
type Packs struct {
	Core   bool
	Browse bool
	Dev    bool
	Files  bool
	Perf   bool
}

// settings is the fully-resolved runtime configuration.
type settings struct {
	Stdio        bool
	HTTP         string // Streamable HTTP bind address when Stdio is false
	CDP          string // Chrome remote-debugging host:port
	MaxBytes     int
	FileRoot     string
	BrowserRoot  string
	BrowserVRoot string
	ToolPrefix   string
	// CDPCallTimeoutSec caps one CDP round trip (default 60); RequestTimeoutSec
	// caps a whole MCP request (default 0 = off, so long tools like evaluate can
	// run; the per-call cap + each tool's own timeout provide the real bounds).
	// Independent; seconds; 0 = disabled.
	CDPCallTimeoutSec int
	RequestTimeoutSec int
	// ActivateOnSelect: when true, tabs select/new raise the window to the
	// foreground (Target.activateTarget). Default false: never steal OS focus.
	ActivateOnSelect bool
	Packs            Packs

	// Stealth enables anti-CDP-detection by default (skip Runtime.enable + inject
	// the stealth init script). Disable with --stealth=false / CDPMCP_STEALTH=0.
	// StealthLock forces that value for every tab and hides the per-tab toggle.
	Stealth     bool
	StealthLock bool
}

func defaultSettings() settings {
	return settings{
		HTTP:              "127.0.0.1:8766",
		CDP:               "127.0.0.1:9222",
		CDPCallTimeoutSec: 60,
		RequestTimeoutSec: 0, // whole-request cap off by default; per-call cap + tool self-bounds govern
		BrowserVRoot:      "/",
		Packs:             Packs{Core: true, Browse: true, Dev: true, Files: true},
		Stealth:           true,
	}
}

// fileConfig mirrors settings with pointer fields so a JSON document can omit a
// key ("unset") versus set it to a zero value. Only present keys overlay.
type fileConfig struct {
	Stdio             *bool      `json:"stdio"`
	HTTP              *string    `json:"http"`
	CDP               *string    `json:"cdp"`
	MaxBytes          *int       `json:"max_bytes"`
	FileRoot          *string    `json:"file_root"`
	BrowserRoot       *string    `json:"browser_root"`
	BrowserVRoot      *string    `json:"browser_vroot"`
	ToolPrefix        *string    `json:"tool_prefix"`
	CDPCallTimeoutSec *int       `json:"cdp_call_timeout_seconds"`
	RequestTimeoutSec *int       `json:"request_timeout_seconds"`
	ActivateOnSelect  *bool      `json:"activate_on_select"`
	Stealth           *bool      `json:"stealth"`
	StealthLock       *bool      `json:"stealth_lock"`
	Packs             *packsFile `json:"packs"`
}

type packsFile struct {
	Core   *bool `json:"core"`
	Browse *bool `json:"browse"`
	Dev    *bool `json:"dev"`
	Files  *bool `json:"files"`
	Perf   *bool `json:"perf"`
}

func (s *settings) applyFileConfig(fc *fileConfig) {
	if fc.Stdio != nil {
		s.Stdio = *fc.Stdio
	}
	if fc.HTTP != nil {
		s.HTTP = *fc.HTTP
	}
	if fc.CDP != nil {
		s.CDP = *fc.CDP
	}
	if fc.MaxBytes != nil {
		s.MaxBytes = *fc.MaxBytes
	}
	if fc.FileRoot != nil {
		s.FileRoot = *fc.FileRoot
	}
	if fc.BrowserRoot != nil {
		s.BrowserRoot = *fc.BrowserRoot
	}
	if fc.BrowserVRoot != nil {
		s.BrowserVRoot = *fc.BrowserVRoot
	}
	if fc.ToolPrefix != nil {
		s.ToolPrefix = *fc.ToolPrefix
	}
	if fc.CDPCallTimeoutSec != nil {
		s.CDPCallTimeoutSec = *fc.CDPCallTimeoutSec
	}
	if fc.RequestTimeoutSec != nil {
		s.RequestTimeoutSec = *fc.RequestTimeoutSec
	}
	if fc.ActivateOnSelect != nil {
		s.ActivateOnSelect = *fc.ActivateOnSelect
	}
	if fc.Stealth != nil {
		s.Stealth = *fc.Stealth
	}
	if fc.StealthLock != nil {
		s.StealthLock = *fc.StealthLock
	}
	if p := fc.Packs; p != nil {
		if p.Core != nil {
			s.Packs.Core = *p.Core
		}
		if p.Browse != nil {
			s.Packs.Browse = *p.Browse
		}
		if p.Dev != nil {
			s.Packs.Dev = *p.Dev
		}
		if p.Files != nil {
			s.Packs.Files = *p.Files
		}
		if p.Perf != nil {
			s.Packs.Perf = *p.Perf
		}
	}
}

// applyEnv overlays CDPMCP_* environment variables. Missing/empty vars are ignored.
func (s *settings) applyEnv(getenv func(string) string) {
	if v := getenv("CDPMCP_STDIO"); v != "" {
		s.Stdio = parseBool(v)
	}
	setStr(&s.HTTP, getenv("CDPMCP_HTTP"))
	setStr(&s.CDP, getenv("CDPMCP_CDP"))
	setStr(&s.FileRoot, getenv("CDPMCP_ROOT"))
	setStr(&s.BrowserRoot, getenv("CDPMCP_BROWSER_ROOT"))
	setStr(&s.BrowserVRoot, getenv("CDPMCP_BROWSER_VROOT"))
	setStr(&s.ToolPrefix, getenv("CDPMCP_TOOL_PREFIX"))
	if v := getenv("CDPMCP_MAX_BYTES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			s.MaxBytes = n
		}
	}
	if v := getenv("CDPMCP_CDP_CALL_TIMEOUT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			s.CDPCallTimeoutSec = n
		}
	}
	if v := getenv("CDPMCP_REQUEST_TIMEOUT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			s.RequestTimeoutSec = n
		}
	}
	if v := getenv("CDPMCP_ACTIVATE_ON_SELECT"); v != "" {
		s.ActivateOnSelect = parseBool(v)
	}
	if v := getenv("CDPMCP_STEALTH"); v != "" {
		s.Stealth = parseBool(v)
	}
	if v := getenv("CDPMCP_STEALTH_LOCK"); v != "" {
		s.StealthLock = parseBool(v)
	}
	if v := getenv("CDPMCP_PACK_CORE"); v != "" {
		s.Packs.Core = parseBool(v)
	}
	if v := getenv("CDPMCP_PACK_BROWSE"); v != "" {
		s.Packs.Browse = parseBool(v)
	}
	if v := getenv("CDPMCP_PACK_DEV"); v != "" {
		s.Packs.Dev = parseBool(v)
	}
	if v := getenv("CDPMCP_PACK_FILES"); v != "" {
		s.Packs.Files = parseBool(v)
	}
	if v := getenv("CDPMCP_PACK_PERF"); v != "" {
		s.Packs.Perf = parseBool(v)
	}
}

// loadConfig parses flags (defining them), then resolves file -> env -> CLI.
func loadConfig() settings {
	configPath := flag.String("config", "", "path to JSON config file (default: $CDPMCP_CONFIG or ./chrome-mcp.json if present)")
	address := flag.String("l", "", "bind Streamable HTTP MCP server at this address")
	stdioMode := flag.Bool("stdio", false, "serve MCP over stdio instead of HTTP")
	cdpAddr := flag.String("cdp", "", "Chrome remote-debugging host:port")
	maxBytes := flag.Int("max-bytes", 0, "cap tool-result text at this many bytes (0 = built-in default)")
	rootDir := flag.String("root", "", "confine file reads/writes (screenshot saveAs, upload/download, ...) to this directory")
	browserRoot := flag.String("browser-root", "", "path the BROWSER sees for the shared dir (Chrome in a container, e.g. /tmp/Downloads)")
	browserVRoot := flag.String("browser-vroot", "", "virtual dir of the file box that --browser-root maps to (e.g. /downloads)")
	cdpCallTimeout := flag.Int("cdp-call-timeout", 60, "per-CDP-call deadline in seconds (0 = no per-call deadline)")
	requestTimeout := flag.Int("request-timeout", 0, "per-MCP-request deadline in seconds (0 = off, the default: long tools like evaluate need room; rely on --cdp-call-timeout + per-tool timeouts)")
	activateOnSelect := flag.Bool("activate-on-select", false, "raise the window to the foreground on tabs select/new (default false: never steal OS focus)")
	stealth := flag.Bool("stealth", true, "anti-CDP-detection: avoid Runtime.enable and inject a stealth init script (default true); --stealth=false restores plain full console capture with no injection")
	stealthLock := flag.Bool("stealth-lock", false, "force the --stealth value for every tab and remove the per-tab stealth toggle (and its tool options/description) entirely")
	flag.Parse()

	// Only flags the user actually set override lower layers.
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })

	cfg := defaultSettings()

	path := *configPath
	if path == "" {
		path = os.Getenv("CDPMCP_CONFIG")
	}
	if path == "" {
		if _, err := os.Stat("chrome-mcp.json"); err == nil {
			path = "chrome-mcp.json"
		}
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			log.Fatalf("read config %s: %v", path, err)
		}
		var fc fileConfig
		if err := json.Unmarshal(b, &fc); err != nil {
			log.Fatalf("parse config %s: %v", path, err)
		}
		cfg.applyFileConfig(&fc)
	}

	cfg.applyEnv(os.Getenv)

	if set["l"] {
		cfg.HTTP = *address
	}
	if set["stdio"] {
		cfg.Stdio = *stdioMode
	}
	if set["cdp"] {
		cfg.CDP = *cdpAddr
	}
	if set["max-bytes"] {
		cfg.MaxBytes = *maxBytes
	}
	if set["root"] {
		cfg.FileRoot = *rootDir
	}
	if set["browser-root"] {
		cfg.BrowserRoot = *browserRoot
	}
	if set["browser-vroot"] {
		cfg.BrowserVRoot = *browserVRoot
	}
	if set["cdp-call-timeout"] {
		cfg.CDPCallTimeoutSec = *cdpCallTimeout
	}
	if set["request-timeout"] {
		cfg.RequestTimeoutSec = *requestTimeout
	}
	if set["activate-on-select"] {
		cfg.ActivateOnSelect = *activateOnSelect
	}
	if set["stealth"] {
		cfg.Stealth = *stealth
	}
	if set["stealth-lock"] {
		cfg.StealthLock = *stealthLock
	}

	// A relative --browser-root is meaningless to Chrome: it resolves the path
	// against Chrome's own working directory (not ours), so downloads land where
	// the server cannot read them — a download that starts then reports
	// "canceled". When the operator means "relative to this server" make it
	// absolute against our cwd. An already-absolute path — including a remote
	// container's POSIX path (absolute on that host) — is left untouched.
	if cfg.BrowserRoot != "" && !filepath.IsAbs(cfg.BrowserRoot) {
		if abs, err := filepath.Abs(cfg.BrowserRoot); err == nil {
			cfg.BrowserRoot = abs
		}
		_ = os.MkdirAll(cfg.BrowserRoot, 0o755)
	}
	return cfg
}

func setStr(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "t", "yes", "y", "on":
		return true
	default:
		return false
	}
}
