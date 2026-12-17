package pricing

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func requireClosed(t *testing.T, ch <-chan struct{}, within time.Duration) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(within):
		t.Fatal("not closed in time")
	}
}

func TestPreloadedAtOnceWithoutGCP(t *testing.T) {
	service := NewService(Options{CacheTTL: time.Hour})
	select {
	case <-service.Preloaded():
		t.Fatal("closed before Preload was called")
	default:
	}
	service.Preload()
	requireClosed(t, service.Preloaded(), time.Second)
	service.Preload() // a second call must not close the channel twice
}

func TestPreloadedAfterAFailedGCPRead(t *testing.T) {
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer catalog.Close()

	service := NewService(Options{CacheTTL: time.Hour, GCPAPIKey: "key"})
	service.gcp = NewGCPPriceLookup(catalog.Client(), catalog.URL, "key", NewGCPCatalogCache(time.Hour))
	service.Preload()

	// A failed read still counts as finished, so readiness isn't held forever
	requireClosed(t, service.Preloaded(), 10*time.Second)
}
