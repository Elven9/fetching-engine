package profile

import "go.yaml.in/yaml/v3"

// rawFile mirrors the profile file. Pointers and nil slices mean "not set", so the merge can
// tell an absent field from a zero one.
type rawFile struct {
	Version    *int                    `yaml:"version"`
	Engine     *rawEngine              `yaml:"engine"`
	Identities map[string]*rawIdentity `yaml:"identities"`
	Defaults   *rawProfile             `yaml:"defaults"`
	Profiles   map[string]*rawProfile  `yaml:"profiles"`
}

type rawEngine struct {
	TLS   *rawTLS   `yaml:"tls"`
	Queue *rawQueue `yaml:"queue"`
	Pools *rawPools `yaml:"pools"`
}

type rawTLS struct {
	Hello *string `yaml:"hello"`
}

type rawQueue struct {
	MaxTotal  *int `yaml:"max_total"`
	MaxPerKey *int `yaml:"max_per_key"`
}

type rawPools struct {
	HTTP   *rawHTTPPool   `yaml:"http"`
	Reader *rawReaderPool `yaml:"reader"`
}

type rawHTTPPool struct {
	MaxInflight *int `yaml:"max_inflight"`
}

type rawReaderPool struct {
	Capacity        *int        `yaml:"capacity"`
	Weights         *rawWeights `yaml:"weights"`
	StarvationAfter *string     `yaml:"starvation_after"`
}

type rawWeights struct {
	Light *int `yaml:"light"`
	Heavy *int `yaml:"heavy"`
}

type rawIdentity struct {
	Cookies   map[string]string `yaml:"cookies"`
	Headers   map[string]string `yaml:"headers"`
	UserAgent string            `yaml:"user_agent"`
	Locale    string            `yaml:"locale"`
	ProxyURL  string            `yaml:"proxy_url"`
}

type rawProfile struct {
	Match    []string    `yaml:"match"`
	Methods  []string    `yaml:"methods"`
	Pacing   *rawPacing  `yaml:"pacing"`
	Routing  *rawRouting `yaml:"routing"`
	Reader   *rawReader  `yaml:"reader"`
	HTTP     *rawHTTP    `yaml:"http"`
	Retry    *rawRetry   `yaml:"retry"`
	Session  *rawSession `yaml:"session"`
	Identity *string     `yaml:"identity"`
}

type rawPacing struct {
	Rate        *string `yaml:"rate"`
	Burst       *int    `yaml:"burst"`
	MaxInflight *int    `yaml:"max_inflight"`
	Key         *string `yaml:"key"`
}

type rawRouting struct {
	Kind      *string  `yaml:"kind"`
	DataPaths []string `yaml:"data_paths"`
}

type rawReader struct {
	Engine          *string      `yaml:"engine"`
	RespondTiming   *string      `yaml:"respond_timing"`
	RespondWith     *string      `yaml:"respond_with"`
	TargetSelector  selectorList `yaml:"target_selector"`
	RemoveSelector  selectorList `yaml:"remove_selector"`
	WaitForSelector selectorList `yaml:"wait_for_selector"`
	Markdown        *rawMarkdown `yaml:"markdown"`
	Timeout         *string      `yaml:"timeout"`
}

type rawMarkdown struct {
	HeadingStyle       *string `yaml:"heading_style"`
	HR                 *string `yaml:"hr"`
	BulletListMarker   *string `yaml:"bullet_list_marker"`
	EmDelimiter        *string `yaml:"em_delimiter"`
	StrongDelimiter    *string `yaml:"strong_delimiter"`
	LinkStyle          *string `yaml:"link_style"`
	LinkReferenceStyle *string `yaml:"link_reference_style"`
}

type rawHTTP struct {
	Timeout         *string `yaml:"timeout"`
	MaxBody         *string `yaml:"max_body"`
	MaxRequestBody  *string `yaml:"max_request_body"`
	FollowRedirects *int    `yaml:"follow_redirects"`
	UserAgent       *string `yaml:"user_agent"`
}

type rawRetry struct {
	MaxAttempts *int     `yaml:"max_attempts"`
	Backoff     *string  `yaml:"backoff"`
	Base        *string  `yaml:"base"`
	Max         *string  `yaml:"max"`
	On          []string `yaml:"on"`
}

type rawSession struct {
	LoginURL *string `yaml:"login_url"`
}

// UnmarshalYAML accepts one selector or a list, for the KnownFields decode pass.
func (s *selectorList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*s = selectorList{n.Value}
		return nil
	}
	var l []string
	if err := n.Decode(&l); err != nil {
		return err
	}
	*s = l
	return nil
}
