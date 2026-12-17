package handlers

import (
	"context"
	"net/http"
	"time"
)

// readyTimeout bounds the cluster check behind one readiness probe.
const readyTimeout = 5 * time.Second

// ClusterChecker reports whether a connected cluster answers.
type ClusterChecker interface {
	Answers(ctx context.Context, name string) error
}

// ProbesHandler answers Kubernetes liveness and readiness probes.
type ProbesHandler struct {
	clusters ClusterChecker
	// requiredCluster, when set, fails readiness until that cluster answers:
	// the cluster kcogs runs in. Other clusters don't affect readiness, since
	// one unreachable remote cluster shouldn't take the UI down.
	requiredCluster string
	// pricesLoaded is closed once prices that load at startup have loaded.
	pricesLoaded <-chan struct{}
	// shuttingDown is closed when kcogs has been told to stop.
	shuttingDown <-chan struct{}
}

// NewProbesHandler creates a probes handler.
func NewProbesHandler(clusters ClusterChecker, requiredCluster string, pricesLoaded, shuttingDown <-chan struct{}) *ProbesHandler {
	return &ProbesHandler{clusters: clusters, requiredCluster: requiredCluster, pricesLoaded: pricesLoaded, shuttingDown: shuttingDown}
}

// Healthz handles GET /healthz: the process is up and serving.
func (h *ProbesHandler) Healthz(w http.ResponseWriter, _ *http.Request) {
	writeProbe(w, http.StatusOK, "ok")
}

// Readyz handles GET /readyz: kcogs isn't shutting down, startup prices have
// loaded and, in-cluster, the cluster kcogs runs in answers.
func (h *ProbesHandler) Readyz(w http.ResponseWriter, r *http.Request) {
	if h.shuttingDown != nil {
		select {
		case <-h.shuttingDown:
			writeProbe(w, http.StatusServiceUnavailable, "shutting down")
			return
		default:
		}
	}
	if h.pricesLoaded != nil {
		select {
		case <-h.pricesLoaded:
		default:
			writeProbe(w, http.StatusServiceUnavailable, "prices are still loading")
			return
		}
	}
	if h.requiredCluster != "" {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		if err := h.clusters.Answers(ctx, h.requiredCluster); err != nil {
			writeProbe(w, http.StatusServiceUnavailable, err.Error())
			return
		}
	}
	writeProbe(w, http.StatusOK, "ok")
}

func writeProbe(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	w.Write([]byte(body + "\n"))
}

// SettingsResponse tells the UI how this kcogs is set up.
type SettingsResponse struct {
	Version string `json:"version"`
	// InCluster is set when kcogs reads the cluster it runs in.
	InCluster bool `json:"inCluster"`
	// AllowClusterChanges is whether the UI may upload kubeconfigs and
	// connect, disconnect, or remove clusters.
	AllowClusterChanges bool `json:"allowClusterChanges"`
}

// SettingsHandler handles GET /api/v1/config.
func SettingsHandler(settings SettingsResponse) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, settings)
	}
}

// RequireClusterChanges refuses requests that change which clusters are
// read, unless changes are allowed.
func RequireClusterChanges(allowed bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if allowed {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			sendJSONError(w, http.StatusForbidden, "Cluster changes are turned off",
				"set KCOGS_ALLOW_CLUSTER_CHANGES=true to allow kubeconfig uploads and cluster changes")
		})
	}
}
