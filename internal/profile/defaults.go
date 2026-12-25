package profile

import "time"

// ChromeUserAgent is the built-in User-Agent of the HTTP backend, matching the Chrome ClientHello.
const ChromeUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"

// BuiltinEngine returns the built-in engine settings, used for anything the file leaves out.
func BuiltinEngine() Engine {
	return Engine{
		TLS:   TLS{Hello: HelloChrome},
		Queue: Queue{MaxTotal: 10000, MaxPerKey: 500},
		Pools: Pools{
			HTTP: HTTPPool{MaxInflight: 32},
			Reader: ReaderPool{
				Capacity:        8,
				Weights:         Weights{Light: 1, Heavy: 3},
				StarvationAfter: 10 * time.Second,
			},
		},
	}
}

// BuiltinDefaults returns a fresh copy of the built-in default profile (admission.md).
func BuiltinDefaults() *Profile {
	return &Profile{
		Name:    DefaultName,
		Methods: []string{"GET"},
		Pacing:  Pacing{Rate: 1, Burst: 1, MaxInflight: 2},
		Routing: Routing{Kind: RoutingAuto, DataPaths: []string{}},
		Reader:  ReaderOptions{RespondWith: "markdown", Timeout: 30 * time.Second},
		HTTP: HTTPOptions{
			Timeout:         30 * time.Second,
			MaxBody:         32 << 20,
			MaxRequestBody:  1 << 20,
			FollowRedirects: 5,
			UserAgent:       ChromeUserAgent,
		},
		Retry: Retry{
			MaxAttempts: 3,
			Backoff:     BackoffExponential,
			Base:        2 * time.Second,
			Max:         2 * time.Minute,
			On:          []string{"backend_unavailable"},
		},
	}
}
