// Package profile holds the engine configuration types: engine-wide settings, identities and
// host profiles. Package admission's loader fills them from the profile file (admission.md).
// Everything here is read-only after startup.
package profile

import "time"

// Config is the loaded, validated and merged profile file.
type Config struct {
	Version    int
	Engine     Engine
	Identities map[string]Identity // by name, unresolved (secret:// references kept)
	// Defaults is the effective default profile: built-in defaults ← file defaults. It is what an
	// unmatched host gets. Its Name is DefaultName.
	Defaults *Profile
	// Profiles are the effective profiles by name, each already merged
	// (built-in ← file defaults ← profile).
	Profiles map[string]*Profile
}

// DefaultName is the name of the built-in default profile. No file profile may use it.
const DefaultName = "default"

// Engine holds the global settings. Queue and pools are read by the Scheduler, TLS by the HTTP
// backend.
type Engine struct {
	TLS   TLS
	Queue Queue
	Pools Pools
}

// TLS selects the HTTP backend's uTLS ClientHello.
type TLS struct {
	Hello string // HelloChrome | HelloFirefox
}

const (
	HelloChrome  = "chrome"
	HelloFirefox = "firefox"
)

type Queue struct {
	MaxTotal  int
	MaxPerKey int
}

type Pools struct {
	HTTP   HTTPPool
	Reader ReaderPool
}

type HTTPPool struct {
	MaxInflight int
}

type ReaderPool struct {
	Capacity        int
	Weights         Weights
	StarvationAfter time.Duration
}

type Weights struct {
	Light int
	Heavy int
}

// Identity is an identity as written in the profile file. Values of Cookies, Headers and
// ProxyURL may be secret://<key> references; they are resolved once at startup (executor.md).
type Identity struct {
	Cookies   map[string]string
	Headers   map[string]string
	UserAgent string
	Locale    string
	ProxyURL  string
}

// Profile is one effective (merged) host profile.
type Profile struct {
	Name     string
	Match    []string // exact hosts or "*.suffix"
	Methods  []string // uppercase
	Pacing   Pacing
	Routing  Routing
	Reader   ReaderOptions
	HTTP     HTTPOptions
	Retry    Retry
	Session  Session
	Identity string // "" = none
}

// Pacing is the token bucket and in-flight cap of one pacing key.
type Pacing struct {
	Rate        float64 // tokens per second ("2/s" = 2, "30/m" = 0.5)
	Burst       int
	MaxInflight int
	// Key is the pacing key. After loading it is never empty for a file profile (defaults to the
	// profile name). It is empty for the built-in defaults: admission derives site:<eTLD+1>.
	Key string
}

const (
	RoutingAuto = "auto"
	RoutingData = "data"
)

type Routing struct {
	Kind      string   // RoutingAuto | RoutingData
	DataPaths []string // globs on the URL path: * within one segment, ** across segments
}

// ReaderOptions are the Reader options of a profile, its only source of Reader options.
type ReaderOptions struct {
	Engine          string // "" (unpinned) | browser | curl | auto ...
	RespondTiming   string // "" (unpinned) | html | visible-content | ...
	RespondWith     string // markdown | html | text
	TargetSelector  []string
	RemoveSelector  []string
	WaitForSelector []string
	Markdown        MarkdownStyle
	Timeout         time.Duration // always sent to Reader
}

// MarkdownStyle is Reader's Turndown pass-through (body "markdown": {...}). Empty = Reader's
// default.
type MarkdownStyle struct {
	HeadingStyle       string
	HR                 string
	BulletListMarker   string
	EmDelimiter        string
	StrongDelimiter    string
	LinkStyle          string
	LinkReferenceStyle string
}

// HTTPOptions are the HTTP backend options of a profile.
type HTTPOptions struct {
	Timeout         time.Duration // response headers and whole body deadline
	MaxBody         int64         // raw response bytes
	MaxRequestBody  int64
	FollowRedirects int
	// UserAgent is the default User-Agent for the HTTP backend when the identity has none.
	// The built-in default is a current Chrome UA, matching the uTLS ClientHello.
	UserAgent string
}

const (
	BackoffExponential = "exponential"
	BackoffConstant    = "constant"
)

type Retry struct {
	MaxAttempts int
	Backoff     string // BackoffExponential | BackoffConstant
	Base        time.Duration
	Max         time.Duration
	On          []string // error classes (executor.md) and target status codes as strings
}

type Session struct {
	// LoginURL is a pattern on the final URL; "*" matches any run of characters. "" = none.
	LoginURL string
}
