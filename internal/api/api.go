// Package api serves the REST API, the live-feed WebSocket and the embedded web UI.
package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"krushnet/internal/alerts"
	"krushnet/internal/devices"
	"krushnet/internal/dhcp"
	"krushnet/internal/dns"
	"krushnet/internal/policy"
	"krushnet/internal/querylog"
	"krushnet/internal/store"
)

// Deps are the components the API reads and controls.
type Deps struct {
	Store        *store.Store
	Devices      *devices.Registry
	Policy       *policy.Engine
	Alerts       *alerts.Engine
	Log          *querylog.Logger
	Resolver     *dns.Resolver
	Cache        *dns.Cache
	DHCP         *dhcp.Server // nil when DHCP is disabled
	Location     *time.Location
	Version      string
	SecureCookie bool
	// UI is the built web app (index.html at its root). May be nil.
	UI fs.FS
}

type API struct {
	Deps
	st           *store.Store
	secureCookie bool
	limiter      *limiter
	setupMu      sync.Mutex
	started      time.Time
}

func New(d Deps) *API {
	return &API{Deps: d, st: d.Store, secureCookie: d.SecureCookie, limiter: newLimiter(), started: time.Now()}
}

// Handler returns the HTTP handler for the API and UI.
func (a *API) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(securityHeaders)

	r.Route("/api", func(r chi.Router) {
		r.Use(middleware.NoCache)
		r.Get("/setup", a.handleSetupStatus)
		r.Post("/setup", a.handleSetup)
		r.Post("/login", a.handleLogin)
		r.Get("/session", a.handleSession)

		r.Group(func(r chi.Router) {
			r.Use(a.requireAuth)
			r.Post("/logout", a.handleLogout)
			r.Post("/password", a.handlePassword)
			r.Get("/status", a.handleStatus)

			r.Get("/devices", a.handleListDevices)
			r.Patch("/devices/{id}", a.handleUpdateDevice)
			r.Post("/devices/{id}/pause", a.handlePauseDevice)
			r.Post("/devices/{id}/merge", a.handleMergeDevice)
			r.Delete("/devices/{id}", a.handleDeleteDevice)

			r.Get("/groups", a.handleListGroups)
			r.Post("/groups", a.handleCreateGroup)
			r.Put("/groups/{id}", a.handleUpdateGroup)
			r.Delete("/groups/{id}", a.handleDeleteGroup)

			r.Get("/schedules", a.handleListSchedules)
			r.Post("/schedules", a.handleCreateSchedule)
			r.Put("/schedules/{id}", a.handleUpdateSchedule)
			r.Delete("/schedules/{id}", a.handleDeleteSchedule)

			r.Get("/rules", a.handleListRules)
			r.Post("/rules", a.handleCreateRule)
			r.Put("/rules/{id}", a.handleUpdateRule)
			r.Delete("/rules/{id}", a.handleDeleteRule)

			r.Get("/queries", a.handleQueries)
			r.Get("/stats", a.handleStats)
			r.Get("/live", a.handleLive)

			r.Get("/alerts", a.handleListAlerts)
			r.Post("/alerts/read", a.handleReadAlerts)

			r.Get("/settings", a.handleGetSettings)
			r.Put("/settings", a.handlePutSettings)
			r.Get("/notifiers", a.handleGetNotifiers)
			r.Put("/notifiers", a.handlePutNotifiers)
			r.Post("/notifiers/test", a.handleTestNotifier)

			r.Get("/leases", a.handleListLeases)
			r.Post("/leases", a.handleReserve)
			r.Delete("/leases/{mac}", a.handleDeleteLease)
		})
		r.NotFound(func(w http.ResponseWriter, r *http.Request) { writeErr(w, http.StatusNotFound, "no such endpoint") })
	})

	if a.UI != nil {
		r.Handle("/*", spaHandler(a.UI))
	}
	return r
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// spaHandler serves static files and falls back to index.html for client-side routes.
func spaHandler(ui fs.FS) http.Handler {
	files := http.FileServer(http.FS(ui))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(ui, p); err != nil {
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("write json", "err", err)
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeInternal(w http.ResponseWriter, err error) {
	slog.Error("api error", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

// writeStoreErr maps store errors to HTTP statuses.
func writeStoreErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case strings.Contains(err.Error(), "UNIQUE constraint failed"):
		writeErr(w, http.StatusConflict, "that name is already in use")
	default:
		writeInternal(w, err)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return 0, false
	}
	return id, true
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func queryInt(r *http.Request, key string) int64 {
	v, _ := strconv.ParseInt(r.URL.Query().Get(key), 10, 64)
	return v
}
