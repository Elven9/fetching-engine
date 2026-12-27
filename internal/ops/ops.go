// Package ops serves the ops listener (metrics.md, Ops Listener): Prometheus metrics on
// /metrics and a liveness check on /healthz. It has no authentication; access is limited by
// the listen or publish address.
package ops

import "net/http"

// Handler returns the ops listener's handler. GET /metrics is served by metrics; GET /healthz
// answers 200 "ok" while serving and 503 "draining" once draining reports true. Any other path
// is 404, and a method other than GET (or HEAD, which ServeMux treats like GET) on a known path
// is 405 with an Allow header.
func Handler(metrics http.Handler, draining func() bool) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if draining() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("draining"))
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}
