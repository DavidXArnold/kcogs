package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/api/handlers"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cluster"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

func router(options RouterOptions) http.Handler {
	return NewRouter(cogs.NewCalculator(cogs.NewRegistry()), store.NewMemoryStore(), cluster.NewManager(), options)
}

func serve(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestInClusterRoutesRefuseClusterChanges(t *testing.T) {
	loaded := make(chan struct{})
	close(loaded)
	h := router(RouterOptions{InCluster: true, AllowClusterChanges: false, PricesLoaded: loaded})

	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/kubeconfig"},
		{http.MethodDelete, "/api/v1/contexts/prod"},
		{http.MethodPost, "/api/v1/clusters"},
		{http.MethodDelete, "/api/v1/clusters/prod"},
	} {
		require.Equal(t, http.StatusForbidden, serve(h, route.method, route.path).Code, route.method+" "+route.path)
	}

	// Reading which clusters are connected still works
	require.Equal(t, http.StatusOK, serve(h, http.MethodGet, "/api/v1/clusters").Code)
	require.Equal(t, http.StatusOK, serve(h, http.MethodGet, "/healthz").Code)
	require.Equal(t, http.StatusOK, serve(h, http.MethodGet, "/readyz").Code)

	var settings handlers.SettingsResponse
	rec := serve(h, http.MethodGet, "/api/v1/config")
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &settings))
	require.True(t, settings.InCluster)
	require.False(t, settings.AllowClusterChanges)
}

func TestLocalRoutesAllowClusterChanges(t *testing.T) {
	h := router(RouterOptions{AllowClusterChanges: true})
	// Reaches the handler, which rejects the empty body rather than the route
	require.Equal(t, http.StatusBadRequest, serve(h, http.MethodPost, "/api/v1/clusters").Code)
}
