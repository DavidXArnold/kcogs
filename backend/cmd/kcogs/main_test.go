package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cluster"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/config"
)

// cleanEnv clears settings the developer's shell or a pod might set.
func cleanEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"KCOGS_PORT", "KCOGS_LOG_LEVEL", "KCOGS_GCP_API_KEY", "KCOGS_PRICING_REFRESH_MINUTES",
		"KCOGS_IN_CLUSTER", "KCOGS_CLUSTER_NAME", "KCOGS_KUBECONFIG", "KCOGS_ALLOW_CLUSTER_CHANGES",
		"KCOGS_AGGREGATED_API", "KCOGS_SECURE_PORT", "KCOGS_TLS_CERT_FILE", "KCOGS_TLS_KEY_FILE",
		"KCOGS_SHUTDOWN_DELAY_SECONDS",
		"KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT",
	} {
		t.Setenv(name, "")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// syncBuffer collects logs written by the server goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startRun runs kcogs on a free port and waits until it answers. Cancel the
// returned context to stop it; the channel then yields run's result.
func startRun(t *testing.T, args ...string) (string, context.CancelFunc, <-chan error, *syncBuffer) {
	t.Helper()
	port := freePort(t)
	t.Setenv("KCOGS_PORT", fmt.Sprint(port))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	logs := &syncBuffer{}
	result := make(chan error, 1)
	go func() { result <- run(ctx, args, logs) }()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	require.Eventually(t, func() bool {
		resp, err := http.Get(base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 20*time.Millisecond, "kcogs never answered /healthz; logs:\n%s", logs)
	return base, cancel, result, logs
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func TestRunServesUntilCancelled(t *testing.T) {
	cleanEnv(t)
	base, cancel, result, logs := startRun(t)

	code, body := get(t, base+"/readyz")
	require.Equal(t, http.StatusOK, code, "ready locally without clusters or GCP")
	require.Equal(t, "ok\n", body)

	code, body = get(t, base+"/api/v1/config")
	require.Equal(t, http.StatusOK, code)
	require.JSONEq(t, `{"version":"dev","inCluster":false,"allowClusterChanges":true}`, body)

	cancel()
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after its context was cancelled")
	}
	require.Contains(t, logs.String(), "kcogs stopped")
	require.NotContains(t, logs.String(), "Server closed", "a clean shutdown is not an error")
}

func TestRunInClusterOutsideAPod(t *testing.T) {
	cleanEnv(t)
	base, _, _, logs := startRun(t, "--in-cluster")

	_, body := get(t, base+"/api/v1/config")
	var settings struct {
		InCluster           bool `json:"inCluster"`
		AllowClusterChanges bool `json:"allowClusterChanges"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &settings))
	require.True(t, settings.InCluster)
	require.False(t, settings.AllowClusterChanges, "off in-cluster by default")

	code, body := get(t, base+"/readyz")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Contains(t, body, "cluster in-cluster is not connected")
	require.Contains(t, logs.String(), "connecting to the cluster kcogs runs in failed")

	resp, err := http.Post(base+"/api/v1/clusters", "application/json", nil)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestRunWithAConfigFile(t *testing.T) {
	cleanEnv(t)
	path := filepath.Join(t.TempDir(), "kcogs.yaml")
	require.NoError(t, os.WriteFile(path, []byte("log:\n  level: debug\nclusters:\n  allowChanges: false\n"), 0o600))
	base, _, _, _ := startRun(t, "--config", path)

	_, body := get(t, base+"/api/v1/config")
	require.Contains(t, body, `"allowClusterChanges":false`)
}

func TestRunErrors(t *testing.T) {
	cleanEnv(t)
	ctx := context.Background()

	require.Error(t, run(ctx, []string{"--no-such-flag"}, io.Discard))
	require.ErrorContains(t, run(ctx, []string{"--config", filepath.Join(t.TempDir(), "missing.yaml")}, io.Discard), "loading config")

	// A taken port stops kcogs instead of leaving it running without a server.
	// Hold it on every interface, as kcogs listens.
	l, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer l.Close()
	t.Setenv("KCOGS_PORT", fmt.Sprint(l.Addr().(*net.TCPAddr).Port))
	done := make(chan error, 1)
	go func() { done <- run(ctx, nil, io.Discard) }()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "serving")
	case <-time.After(10 * time.Second):
		t.Fatal("run kept going with its port taken")
	}
}

func TestRequiredCluster(t *testing.T) {
	require.Equal(t, "", requiredCluster(config.ClustersConfig{InClusterName: "prod"}))
	require.Equal(t, "prod", requiredCluster(config.ClustersConfig{InCluster: true, InClusterName: "prod"}))
}

func TestConnectConfiguredClustersFromAKubeconfig(t *testing.T) {
	cleanEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"kind":"NamespaceList","apiVersion":"v1","metadata":{},"items":[]}`)
	}))
	defer up.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer down.Close()

	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- {name: up, cluster: {server: %q}}
- {name: down, cluster: {server: %q}}
users:
- {name: u, user: {token: t}}
contexts:
- {name: up, context: {cluster: up, user: u}}
- {name: down, context: {cluster: down, user: u}}
`, up.URL, down.URL)
	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(path, []byte(kubeconfig), 0o600))

	var logs bytes.Buffer
	manager := cluster.NewManager()
	connectConfiguredClusters(config.ClustersConfig{Kubeconfig: path}, manager, slog.New(slog.NewJSONHandler(&logs, nil)))

	clusters := manager.ListClusters()
	require.Len(t, clusters, 1)
	require.Equal(t, "up", clusters[0].Name)
	require.Contains(t, logs.String(), "connected kubeconfig contexts")
	require.Contains(t, logs.String(), "some kubeconfig contexts did not connect")
	require.Contains(t, logs.String(), "context down")
}

func TestRunKeepsServingThroughTheShutdownDelay(t *testing.T) {
	cleanEnv(t)
	t.Setenv("KCOGS_SHUTDOWN_DELAY_SECONDS", "1")
	base, cancel, result, logs := startRun(t)

	stopped := time.Now()
	cancel()
	// Not ready at once, so Kubernetes stops sending new requests...
	require.Eventually(t, func() bool {
		code, body := get(t, base+"/readyz")
		return code == http.StatusServiceUnavailable && body == "shutting down\n"
	}, 500*time.Millisecond, 10*time.Millisecond)
	// ...while requests already on their way are still answered
	code, _ := get(t, base+"/api/v1/config")
	require.Equal(t, http.StatusOK, code)

	select {
	case err := <-result:
		require.NoError(t, err)
		require.GreaterOrEqual(t, time.Since(stopped), time.Second, "waited out the delay")
	case <-time.After(10 * time.Second):
		t.Fatal("run didn't stop after the delay")
	}
	require.Contains(t, logs.String(), `"msg":"shutting down after a delay"`)
	_, err := http.Get(base + "/healthz")
	require.Error(t, err, "the port is closed afterwards")
}
