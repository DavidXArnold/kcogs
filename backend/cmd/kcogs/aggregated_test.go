package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	costv1alpha1 "github.com/johnjeffers/infra-utilities/kcogs/backend/internal/apis/cost/v1alpha1"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/config"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/costapi"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/costapi/costapitest"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/testcerts"
)

// fakeInClusterClient makes the aggregated API talk to the given client.
func fakeInClusterClient(t *testing.T, client kubernetes.Interface, err error) {
	t.Helper()
	original := newInClusterClient
	newInClusterClient = func() (kubernetes.Interface, error) { return client, err }
	t.Cleanup(func() { newInClusterClient = original })
}

// aggregatedArgs are the flags the Helm chart passes, with a fresh serving
// certificate and secure port.
func aggregatedArgs(t *testing.T) ([]string, *testcerts.CA, int) {
	t.Helper()
	ca := testcerts.NewCA(t, "serving-ca")
	certFile, keyFile := ca.Server(t).WriteFiles(t, t.TempDir())
	port := freePort(t)
	return []string{
		"--in-cluster", "--aggregated-api", fmt.Sprintf("--secure-port=%d", port),
		"--tls-cert-file=" + certFile, "--tls-private-key-file=" + keyFile,
	}, ca, port
}

func TestRunServesTheAggregatedAPI(t *testing.T) {
	cleanEnv(t)
	t.Setenv("KCOGS_CLUSTER_NAME", "prod")
	cluster := costapitest.NewCluster(t)
	cluster.SetAllow(func(authorizationv1.SubjectAccessReviewSpec) bool { return true })
	fakeInClusterClient(t, cluster.Client, nil)
	args, ca, securePort := aggregatedArgs(t)

	_, cancel, result, logs := startRun(t, args...)
	require.Contains(t, logs.String(), `"msg":"serving the aggregated API"`)
	require.Contains(t, logs.String(), `"aggregatedAPI":true`)

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.Pool()}}, Timeout: 10 * time.Second}
	get := func(path, token string) (int, []byte) {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("https://127.0.0.1:%d%s", securePort, path), nil)
		require.NoError(t, err)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, body
	}

	code, body := get("/apis/cost.kcogs.io/v1alpha1/clustercosts/prod", "alice-token")
	require.Equal(t, http.StatusOK, code, string(body))
	var cc costv1alpha1.ClusterCost
	require.NoError(t, json.Unmarshal(body, &cc))
	require.Equal(t, "prod", cc.Name, "named after KCOGS_CLUSTER_NAME")
	require.Equal(t, "alice", cluster.LastSAR().User)

	code, _ = get("/apis/cost.kcogs.io/v1alpha1/clustercosts", "")
	require.Equal(t, http.StatusUnauthorized, code)

	cancel()
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("run didn't stop")
	}
	_, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", securePort), time.Second)
	require.Error(t, err, "the secure port is closed")
}

func TestRunAggregatedAPIErrors(t *testing.T) {
	cleanEnv(t)
	ctx := context.Background()

	t.Run("needs in-cluster mode", func(t *testing.T) {
		args, _, _ := aggregatedArgs(t)
		require.ErrorContains(t, run(ctx, args[1:], io.Discard), "needs in-cluster mode")
	})

	t.Run("needs a client", func(t *testing.T) {
		fakeInClusterClient(t, nil, errors.New("not in a pod"))
		args, _, _ := aggregatedArgs(t)
		require.ErrorContains(t, run(ctx, args, io.Discard), "aggregated API: not in a pod")
	})

	t.Run("needs the authentication ConfigMap", func(t *testing.T) {
		fakeInClusterClient(t, fake.NewClientset(), nil)
		args, _, _ := aggregatedArgs(t)
		require.ErrorContains(t, run(ctx, args, io.Discard), "extension-apiserver-authentication-reader")
	})

	t.Run("needs a certificate", func(t *testing.T) {
		fakeInClusterClient(t, costapitest.NewCluster(t).Client, nil)
		args, _, _ := aggregatedArgs(t)
		args[3] = "--tls-cert-file=/nonexistent/tls.crt"
		require.ErrorContains(t, run(ctx, args, io.Discard), "reading the serving certificate")
	})

	t.Run("needs a free secure port", func(t *testing.T) {
		fakeInClusterClient(t, costapitest.NewCluster(t).Client, nil)
		args, _, port := aggregatedArgs(t)
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		require.NoError(t, err)
		defer l.Close()
		t.Setenv("KCOGS_PORT", fmt.Sprint(freePort(t)))
		require.ErrorContains(t, run(ctx, args, io.Discard), "aggregated API: listen")
	})
}

// fakeAggregated replaces the aggregated API with serve.
func fakeAggregated(t *testing.T, serve func(ctx context.Context) error) {
	t.Helper()
	original := startAggregated
	startAggregated = func(ctx context.Context, _ config.AggregatedAPIConfig, _ costapi.Source, _ string) (func() error, error) {
		return func() error { return serve(ctx) }, nil
	}
	t.Cleanup(func() { startAggregated = original })
}

func TestRunStopsWhenTheAggregatedAPIFails(t *testing.T) {
	cleanEnv(t)
	fakeAggregated(t, func(context.Context) error { return errors.New("serving the aggregated API: listener closed") })
	args, _, _ := aggregatedArgs(t)
	t.Setenv("KCOGS_PORT", fmt.Sprint(freePort(t)))

	done := make(chan error, 1)
	go func() { done <- run(context.Background(), args, io.Discard) }()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "listener closed", "the UI isn't left running without the API it was asked to serve")
	case <-time.After(10 * time.Second):
		t.Fatal("run kept going")
	}
}

func TestRunReportsAnAggregatedAPIShutdownError(t *testing.T) {
	cleanEnv(t)
	fakeAggregated(t, func(ctx context.Context) error {
		<-ctx.Done()
		return errors.New("shutting down the aggregated API: timed out")
	})
	args, _, _ := aggregatedArgs(t)
	_, cancel, result, _ := startRun(t, args...)
	cancel()
	require.ErrorContains(t, <-result, "timed out")
}

func TestRunKeepsTheAggregatedAPIServingThroughTheShutdownDelay(t *testing.T) {
	cleanEnv(t)
	t.Setenv("KCOGS_CLUSTER_NAME", "prod")
	t.Setenv("KCOGS_SHUTDOWN_DELAY_SECONDS", "1")
	cluster := costapitest.NewCluster(t)
	cluster.SetAllow(func(authorizationv1.SubjectAccessReviewSpec) bool { return true })
	fakeInClusterClient(t, cluster.Client, nil)
	args, ca, securePort := aggregatedArgs(t)
	_, cancel, result, _ := startRun(t, args...)

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.Pool()}}, Timeout: 5 * time.Second}
	get := func() (int, error) {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("https://127.0.0.1:%d/apis/cost.kcogs.io/v1alpha1/clustercosts", securePort), nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer alice-token")
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}

	cancel()
	// kube-apiserver may still send requests while the pod is being replaced
	time.Sleep(200 * time.Millisecond)
	code, err := get()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, "still answering during the delay")

	require.NoError(t, <-result)
	_, err = get()
	require.Error(t, err, "closed after the delay")
}
