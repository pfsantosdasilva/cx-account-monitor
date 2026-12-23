// Package httpapi builds the HTTP handler of the API.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/queue"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/version"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/web"
)

// Checker probes one dependency. Check must return when ctx expires.
type Checker interface {
	Name() string
	Check(ctx context.Context) error
}

// Options configure the handler.
type Options struct {
	Checkers     []Checker
	CheckTimeout time.Duration // timeout for one round of checks, default 2s
	// ReadyTTL is how long a readiness result is reused, so /readyz does not
	// call the dependencies on every request. Zero means 5s; negative disables.
	ReadyTTL time.Duration
	Logger   *slog.Logger

	// Publisher queues ingested events; POST /v1/events exists only when set.
	Publisher      queue.Publisher
	IngestToken    string           // bearer token of POST /v1/events
	PublishTimeout time.Duration    // default 5s
	Now            func() time.Time // default time.Now

	// ReadModel serves GET /v1/accounts and /v1/incidents; they exist only when set.
	ReadModel ReadModel

	// Analytics serves GET /v1/analytics/top-errors; it exists only when set.
	Analytics Analytics

	// Web serves the dashboard on web.Paths; they exist only when set.
	Web http.Handler
}

type api struct {
	opts Options

	mu        sync.Mutex // guards the cached readiness result
	ready     bool
	checkedAt time.Time
}

// New returns the API handler.
func New(opts Options) http.Handler {
	if opts.CheckTimeout <= 0 {
		opts.CheckTimeout = 2 * time.Second
	}
	if opts.ReadyTTL == 0 {
		opts.ReadyTTL = 5 * time.Second
	}
	if opts.PublishTimeout <= 0 {
		opts.PublishTimeout = 5 * time.Second
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	a := &api{opts: opts}
	mux := http.NewServeMux()
	get := func(path string, h http.HandlerFunc) {
		mux.HandleFunc("GET "+path, h) // also serves HEAD
		mux.HandleFunc(path, methodNotAllowed("GET, HEAD"))
	}
	get("/healthz", a.healthz)
	get("/readyz", a.readyz)
	if opts.Publisher != nil {
		mux.HandleFunc("POST /v1/events", a.postEvents)
		mux.HandleFunc("/v1/events", methodNotAllowed("POST"))
	}
	if opts.ReadModel != nil {
		get("/v1/accounts", a.getAccounts)
		get("/v1/incidents", a.getIncidents)
	}
	if opts.Analytics != nil {
		get("/v1/analytics/top-errors", a.getTopErrors)
	}
	if opts.Web != nil {
		for _, path := range web.Paths {
			if path == "/" {
				path = "/{$}" // the root only: other unknown paths stay a JSON 404
			}
			get(path, opts.Web.ServeHTTP)
		}
	}
	mux.HandleFunc("/", notFound)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes the one error shape of the API.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]map[string]string{"error": {"code": code, "message": message}})
}

func notFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "not_found", "Resource not found")
}

func methodNotAllowed(allow string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", allow)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
	}
}

func (a *api) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version.Version})
}

func (a *api) readyz(w http.ResponseWriter, r *http.Request) {
	if a.checkReady(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
}

// checkReady returns the cached result or runs all checkers concurrently.
// Failures are logged, never returned to the client.
func (a *api) checkReady(parent context.Context) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.checkedAt.IsZero() && time.Since(a.checkedAt) < a.opts.ReadyTTL {
		return a.ready
	}
	// A client that hangs up must not leave a false "unavailable" in the cache.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), a.opts.CheckTimeout)
	defer cancel()

	errs := make([]error, len(a.opts.Checkers))
	var wg sync.WaitGroup
	for i, c := range a.opts.Checkers {
		wg.Go(func() { errs[i] = c.Check(ctx) })
	}
	wg.Wait()

	a.ready = true
	for i, err := range errs {
		if err != nil {
			a.ready = false
			a.opts.Logger.Warn("readiness check failed", "dependency", a.opts.Checkers[i].Name(), "error", err.Error())
		}
	}
	a.checkedAt = time.Now()
	return a.ready
}
