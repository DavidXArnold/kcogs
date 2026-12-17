package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

type fakeClusters map[string]error

func (f fakeClusters) Answers(_ context.Context, name string) error {
	err, ok := f[name]
	if !ok {
		return errors.New("not connected")
	}
	return err
}

func probe(t *testing.T, handler http.HandlerFunc) int {
	t.Helper()
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec.Code
}

func TestHealthzIsAlwaysOK(t *testing.T) {
	h := NewProbesHandler(fakeClusters{}, "in-cluster", make(chan struct{}), nil)
	require.Equal(t, http.StatusOK, probe(t, h.Healthz))
}

func TestReadyzWaitsForPrices(t *testing.T) {
	loaded := make(chan struct{})
	h := NewProbesHandler(fakeClusters{}, "", loaded, nil)
	require.Equal(t, http.StatusServiceUnavailable, probe(t, h.Readyz))
	close(loaded)
	require.Equal(t, http.StatusOK, probe(t, h.Readyz))
}

func TestReadyzWaitsForTheRequiredCluster(t *testing.T) {
	loaded := make(chan struct{})
	close(loaded)
	clusters := fakeClusters{"in-cluster": errors.New("connection refused"), "remote": nil}
	h := NewProbesHandler(clusters, "in-cluster", loaded, nil)
	require.Equal(t, http.StatusServiceUnavailable, probe(t, h.Readyz))
	clusters["in-cluster"] = nil
	require.Equal(t, http.StatusOK, probe(t, h.Readyz))
}

func TestReadyzIgnoresClustersWhenNoneIsRequired(t *testing.T) {
	loaded := make(chan struct{})
	close(loaded)
	h := NewProbesHandler(fakeClusters{"remote": errors.New("down")}, "", loaded, nil)
	require.Equal(t, http.StatusOK, probe(t, h.Readyz))
}

func TestClusterChangesCanBeTurnedOff(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	rec := httptest.NewRecorder()
	RequireClusterChanges(false)(next).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/kubeconfig", nil))
	require.Equal(t, http.StatusForbidden, rec.Code)

	rec = httptest.NewRecorder()
	RequireClusterChanges(true)(next).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/kubeconfig", nil))
	require.Equal(t, http.StatusNoContent, rec.Code)
}

func TestSettingsHandler(t *testing.T) {
	rec := httptest.NewRecorder()
	SettingsHandler(SettingsResponse{Version: "1.2.3", InCluster: true})(rec, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.JSONEq(t, `{"version":"1.2.3","inCluster":true,"allowClusterChanges":false}`, rec.Body.String())
}

func TestRefusedClusterChangesSayHowToAllowThem(t *testing.T) {
	rec := httptest.NewRecorder()
	RequireClusterChanges(false)(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/clusters/prod", nil))
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), "KCOGS_ALLOW_CLUSTER_CHANGES=true")
}

func TestReadyzFailsWhileShuttingDown(t *testing.T) {
	loaded, shuttingDown := make(chan struct{}), make(chan struct{})
	close(loaded)
	h := NewProbesHandler(fakeClusters{"in-cluster": nil}, "in-cluster", loaded, shuttingDown)
	require.Equal(t, http.StatusOK, probe(t, h.Readyz))

	close(shuttingDown)
	rec := httptest.NewRecorder()
	h.Readyz(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "shutting down\n", rec.Body.String())
	require.Equal(t, http.StatusOK, probe(t, h.Healthz), "still alive while draining")
}
