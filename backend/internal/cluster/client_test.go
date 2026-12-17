package cluster

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// fakeAPIServer answers the namespace list IsHealthy makes, or fails it.
func fakeAPIServer(t *testing.T, healthy bool) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy || r.URL.Path != "/api/v1/namespaces" {
			http.Error(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":500}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"kind":"NamespaceList","apiVersion":"v1","metadata":{},"items":[]}`)
	}))
	t.Cleanup(server.Close)
	return server
}

// kubeconfigFile writes a kubeconfig with one context per server, named
// after the map key, and returns its path.
func kubeconfigFile(t *testing.T, servers map[string]string) string {
	t.Helper()
	content := "apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user:\n    token: t\nclusters:\n"
	for name, url := range servers {
		content += fmt.Sprintf("- name: %s\n  cluster:\n    server: %s\n", name, url)
	}
	content += "contexts:\n"
	for name := range servers {
		content += fmt.Sprintf("- name: %s\n  context:\n    cluster: %s\n    user: u\n", name, name)
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestNewClientFromRESTConfig(t *testing.T) {
	server := fakeAPIServer(t, true)
	client, err := NewClientFromRESTConfig("prod", "prod-context", &rest.Config{Host: server.URL})
	require.NoError(t, err)
	require.Equal(t, "prod", client.Name())
	require.Equal(t, "prod-context", client.Context())
	require.NoError(t, client.IsHealthy(context.Background()))
}

func TestLoadKubeconfigFileConnectsEveryContextThatAnswers(t *testing.T) {
	up := fakeAPIServer(t, true)
	down := fakeAPIServer(t, false)
	path := kubeconfigFile(t, map[string]string{"zeta": up.URL, "alpha": up.URL, "broken": down.URL})

	m := NewManager()
	connected, err := m.LoadKubeconfigFile(context.Background(), path)

	require.Equal(t, []string{"alpha", "zeta"}, connected, "sorted, without the one that failed")
	require.ErrorContains(t, err, "context broken")
	require.True(t, m.HasKubeconfig())
	require.Equal(t, path, m.GetKubeconfigFilename())
	names := []string{}
	for _, c := range m.ListClusters() {
		names = append(names, c.Name)
		require.Equal(t, c.Name, c.Context, "each cluster is named after its context")
	}
	require.ElementsMatch(t, []string{"alpha", "zeta"}, names)
}

func TestLoadKubeconfigFileErrors(t *testing.T) {
	m := NewManager()
	_, err := m.LoadKubeconfigFile(context.Background(), filepath.Join(t.TempDir(), "missing"))
	require.ErrorContains(t, err, "reading kubeconfig")

	invalid := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(invalid, []byte("{not yaml"), 0o600))
	_, err = m.LoadKubeconfigFile(context.Background(), invalid)
	require.ErrorContains(t, err, "parsing kubeconfig")
	require.Empty(t, m.ListClusters())
}

// fakeInCluster makes AddInCluster read the given config instead of the
// pod's service account.
func fakeInCluster(t *testing.T, config *rest.Config, err error) {
	t.Helper()
	original := inClusterConfig
	inClusterConfig = func() (*rest.Config, error) { return config, err }
	t.Cleanup(func() { inClusterConfig = original })
}

func TestAddInClusterAddsTheClusterEvenWhenItDoesntAnswerYet(t *testing.T) {
	down := fakeAPIServer(t, false)
	fakeInCluster(t, &rest.Config{Host: down.URL}, nil)

	m := NewManager()
	require.NoError(t, m.AddInCluster("prod"))

	client, ok := m.GetCluster("prod")
	require.True(t, ok)
	require.Equal(t, InClusterContext, client.Context())
	require.ErrorContains(t, m.Answers(context.Background(), "prod"), "cluster prod")
}

func TestAddInClusterRefusesADuplicateName(t *testing.T) {
	server := fakeAPIServer(t, true)
	fakeInCluster(t, &rest.Config{Host: server.URL}, nil)

	m := NewManager()
	require.NoError(t, m.AddInCluster("prod"))
	require.ErrorContains(t, m.AddInCluster("prod"), `"prod" is already connected`)
}

func TestAddInClusterOutsideAPod(t *testing.T) {
	fakeInCluster(t, nil, errors.New("KUBERNETES_SERVICE_HOST must be defined"))
	m := NewManager()
	require.ErrorContains(t, m.AddInCluster("prod"), "reading in-cluster config")
	require.Empty(t, m.ListClusters())
}

func TestAnswers(t *testing.T) {
	server := fakeAPIServer(t, true)
	fakeInCluster(t, &rest.Config{Host: server.URL}, nil)
	m := NewManager()

	require.ErrorContains(t, m.Answers(context.Background(), "prod"), "cluster prod is not connected")
	require.NoError(t, m.AddInCluster("prod"))
	require.NoError(t, m.Answers(context.Background(), "prod"))
}

func TestNewClientFromRESTConfigRejectsAnInvalidConfig(t *testing.T) {
	_, err := NewClientFromRESTConfig("bad", "bad", &rest.Config{Host: "https://example.com", QPS: 1, Burst: 0})
	require.ErrorContains(t, err, "creating clientset")

	fakeInCluster(t, &rest.Config{Host: "https://example.com", QPS: 1, Burst: 0}, nil)
	require.ErrorContains(t, NewManager().AddInCluster("prod"), "creating clientset")
}

func TestKubeconfigsMergeAndContextsCanBeRemoved(t *testing.T) {
	server := fakeAPIServer(t, true)
	first := kubeconfigFile(t, map[string]string{"a": server.URL})
	second := kubeconfigFile(t, map[string]string{"b": server.URL})
	contentA, err := os.ReadFile(first)
	require.NoError(t, err)
	contentB, err := os.ReadFile(second)
	require.NoError(t, err)

	m := NewManager()
	require.ErrorContains(t, m.AddCluster(context.Background(), "a", "a"), "kubeconfig not loaded")
	require.NoError(t, m.AddKubeconfigContent(contentA, "a.yaml"))
	require.NoError(t, m.AddKubeconfigContent(contentB, "b.yaml"))
	require.Equal(t, "a.yaml, b.yaml", m.GetKubeconfigFilename())
	require.ErrorContains(t, m.AddKubeconfigContent([]byte("{bad"), "c.yaml"), "parsing kubeconfig")

	contexts, err := m.ListContexts()
	require.NoError(t, err)
	require.Len(t, contexts, 2)

	require.NoError(t, m.AddCluster(context.Background(), "a", "a"))
	require.NoError(t, m.AddCluster(context.Background(), "b", "b"))
	require.Error(t, m.AddCluster(context.Background(), "missing", "missing"), "unknown context")

	m.RemoveCluster("a")
	_, ok := m.GetCluster("a")
	require.False(t, ok)

	// Removing a context disconnects it and drops its cluster and user once
	// no other context uses them; "b" shares user "u" with nothing left.
	m.RemoveContext("b")
	require.Empty(t, m.ListClusters())
	contexts, err = m.ListContexts()
	require.NoError(t, err)
	require.Len(t, contexts, 1)
	require.Equal(t, "a", contexts[0].Name)
}

func TestSetKubeconfigContentReplacesConnections(t *testing.T) {
	server := fakeAPIServer(t, true)
	content, err := os.ReadFile(kubeconfigFile(t, map[string]string{"a": server.URL}))
	require.NoError(t, err)

	m := NewManager()
	require.NoError(t, m.SetKubeconfigContent(content, "a.yaml"))
	require.NoError(t, m.AddCluster(context.Background(), "a", "a"))
	require.NoError(t, m.SetKubeconfigContent(content, "again.yaml"))
	require.Empty(t, m.ListClusters())
	require.Equal(t, "again.yaml", m.GetKubeconfigFilename())
	require.ErrorContains(t, m.SetKubeconfigContent([]byte("{bad"), "bad.yaml"), "parsing kubeconfig")
}

func TestInClusterClient(t *testing.T) {
	server := fakeAPIServer(t, true)
	fakeInCluster(t, &rest.Config{Host: server.URL}, nil)
	client, err := InClusterClient()
	require.NoError(t, err)
	_, err = client.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err, "talks to the cluster the config points at")

	fakeInCluster(t, nil, errors.New("KUBERNETES_SERVICE_HOST must be defined"))
	_, err = InClusterClient()
	require.ErrorContains(t, err, "reading in-cluster config")
}
