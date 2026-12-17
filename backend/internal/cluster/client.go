package cluster

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/clientcmd/api"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
)

// Client provides access to a Kubernetes cluster
type Client struct {
	name      string
	context   string
	clientset kubernetes.Interface
}

// NewClientFromConfig creates a new cluster client from a parsed kubeconfig
func NewClientFromConfig(name string, config *api.Config, contextName string) (*Client, error) {
	clientConfig := clientcmd.NewNonInteractiveClientConfig(*config, contextName, &clientcmd.ConfigOverrides{}, nil)
	restConfig, err := clientConfig.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("building config for context %s: %w", contextName, err)
	}
	return NewClientFromRESTConfig(name, contextName, restConfig)
}

// NewClientFromRESTConfig creates a cluster client from a REST config, such
// as rest.InClusterConfig's. contextName is what the UI shows as its context.
func NewClientFromRESTConfig(name, contextName string, restConfig *rest.Config) (*Client, error) {
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("creating clientset: %w", err)
	}

	return &Client{
		name:      name,
		context:   contextName,
		clientset: clientset,
	}, nil
}

// InClusterContext is the context shown for the cluster kcogs runs in.
const InClusterContext = "in-cluster"

// inClusterConfig reads the pod's service account. Tests replace it, since
// the real one reads fixed paths under /var/run/secrets.
var inClusterConfig = rest.InClusterConfig

// Name returns the cluster name
func (c *Client) Name() string {
	return c.name
}

// Context returns the kubeconfig context name
func (c *Client) Context() string {
	return c.context
}

// IsHealthy checks cluster connectivity
func (c *Client) IsHealthy(ctx context.Context) error {
	_, err := c.clientset.CoreV1().Namespaces().List(ctx, metav1.ListOptions{Limit: 1})
	return err
}

// Manager manages multiple cluster connections
type Manager struct {
	mu         sync.RWMutex
	clients    map[string]*Client
	kubeconfig *api.Config
	filename   string
}

// NewManager creates a new cluster manager
func NewManager() *Manager {
	return &Manager{
		clients: make(map[string]*Client),
	}
}

// SetKubeconfigContent sets the kubeconfig from file content (replaces existing)
func (m *Manager) SetKubeconfigContent(content []byte, filename string) error {
	config, err := clientcmd.Load(content)
	if err != nil {
		return fmt.Errorf("parsing kubeconfig: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.kubeconfig = config
	m.filename = filename
	// Clear existing connections when kubeconfig changes
	m.clients = make(map[string]*Client)
	return nil
}

// AddKubeconfigContent merges a kubeconfig into the existing one
func (m *Manager) AddKubeconfigContent(content []byte, filename string) error {
	config, err := clientcmd.Load(content)
	if err != nil {
		return fmt.Errorf("parsing kubeconfig: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.kubeconfig == nil {
		m.kubeconfig = config
		m.filename = filename
		return nil
	}

	// Merge contexts, clusters, and users from new config into existing
	for name, ctx := range config.Contexts {
		m.kubeconfig.Contexts[name] = ctx
	}
	for name, cluster := range config.Clusters {
		m.kubeconfig.Clusters[name] = cluster
	}
	for name, user := range config.AuthInfos {
		m.kubeconfig.AuthInfos[name] = user
	}

	// Append filename
	if m.filename != "" {
		m.filename = m.filename + ", " + filename
	} else {
		m.filename = filename
	}

	return nil
}

// GetKubeconfigFilename returns the filename of the loaded kubeconfig
func (m *Manager) GetKubeconfigFilename() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.filename
}

// HasKubeconfig returns true if a kubeconfig is loaded
func (m *Manager) HasKubeconfig() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.kubeconfig != nil
}

// ListContexts returns all contexts from the kubeconfig
func (m *Manager) ListContexts() ([]ContextInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.kubeconfig == nil {
		return nil, nil
	}

	contexts := make([]ContextInfo, 0, len(m.kubeconfig.Contexts))
	for name, ctx := range m.kubeconfig.Contexts {
		contexts = append(contexts, ContextInfo{
			Name:      name,
			Cluster:   ctx.Cluster,
			IsCurrent: name == m.kubeconfig.CurrentContext,
		})
	}

	return contexts, nil
}

// ContextInfo holds information about a kubeconfig context
type ContextInfo struct {
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	IsCurrent bool   `json:"isCurrent"`
}

// AddCluster adds a cluster connection using a kubeconfig context
func (m *Manager) AddCluster(ctx context.Context, name, contextName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.kubeconfig == nil {
		return fmt.Errorf("kubeconfig not loaded")
	}

	client, err := NewClientFromConfig(name, m.kubeconfig, contextName)
	if err != nil {
		return err
	}

	// Verify connectivity
	if err := client.IsHealthy(ctx); err != nil {
		return fmt.Errorf("cluster not healthy: %w", err)
	}

	m.clients[name] = client
	return nil
}

// LoadKubeconfigFile reads a kubeconfig at startup and connects each of its
// contexts, named after the context. It returns the contexts it connected and
// why the others failed; one context failing does not stop the rest.
func (m *Manager) LoadKubeconfigFile(ctx context.Context, path string) ([]string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading kubeconfig: %w", err)
	}
	if err := m.AddKubeconfigContent(content, path); err != nil {
		return nil, err
	}
	contexts, err := m.ListContexts()
	if err != nil {
		return nil, err
	}
	var connected []string
	var errs []error
	for _, c := range contexts {
		if err := m.AddCluster(ctx, c.Name, c.Name); err != nil {
			errs = append(errs, fmt.Errorf("context %s: %w", c.Name, err))
			continue
		}
		connected = append(connected, c.Name)
	}
	slices.Sort(connected)
	return connected, errors.Join(errs...)
}

// InClusterClient is a client for the cluster kcogs runs in, using its pod's
// service account.
func InClusterClient() (kubernetes.Interface, error) {
	restConfig, err := inClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("reading in-cluster config: %w", err)
	}
	return kubernetes.NewForConfig(restConfig)
}

// AddInCluster connects to the cluster kcogs runs in, using its pod's
// service account. The cluster is added without checking that it answers, so
// a failure at startup is not permanent; Answers checks it later.
func (m *Manager) AddInCluster(name string) error {
	restConfig, err := inClusterConfig()
	if err != nil {
		return fmt.Errorf("reading in-cluster config: %w", err)
	}
	client, err := NewClientFromRESTConfig(name, InClusterContext, restConfig)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.clients[name]; exists {
		return fmt.Errorf("a cluster named %q is already connected", name)
	}
	m.clients[name] = client
	return nil
}

// Answers reports whether the named connected cluster answers.
func (m *Manager) Answers(ctx context.Context, name string) error {
	client, ok := m.GetCluster(name)
	if !ok {
		return fmt.Errorf("cluster %s is not connected", name)
	}
	if err := client.IsHealthy(ctx); err != nil {
		return fmt.Errorf("cluster %s: %w", name, err)
	}
	return nil
}

// RemoveCluster removes a cluster connection
func (m *Manager) RemoveCluster(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.clients, name)
}

// RemoveContext removes a context from the kubeconfig and disconnects if connected
func (m *Manager) RemoveContext(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Remove from connected clients
	delete(m.clients, name)

	// Remove from kubeconfig
	if m.kubeconfig != nil {
		if ctx, ok := m.kubeconfig.Contexts[name]; ok {
			// Remove the context
			delete(m.kubeconfig.Contexts, name)
			// Also remove the associated cluster and user if not used by other contexts
			clusterInUse := false
			userInUse := false
			for _, otherCtx := range m.kubeconfig.Contexts {
				if otherCtx.Cluster == ctx.Cluster {
					clusterInUse = true
				}
				if otherCtx.AuthInfo == ctx.AuthInfo {
					userInUse = true
				}
			}
			if !clusterInUse {
				delete(m.kubeconfig.Clusters, ctx.Cluster)
			}
			if !userInUse {
				delete(m.kubeconfig.AuthInfos, ctx.AuthInfo)
			}
		}
	}
}

// GetCluster returns a specific cluster client
func (m *Manager) GetCluster(name string) (*Client, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	client, ok := m.clients[name]
	return client, ok
}

// ListClusters returns info about all connected clusters
func (m *Manager) ListClusters() []ClusterInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()

	infos := make([]ClusterInfo, 0, len(m.clients))
	for name, client := range m.clients {
		infos = append(infos, ClusterInfo{
			Name:    name,
			Context: client.Context(),
			Status:  "connected",
		})
	}
	return infos
}

// ClusterInfo holds information about a connected cluster
type ClusterInfo struct {
	Name    string `json:"name"`
	Context string `json:"context"`
	Status  string `json:"status"`
}

// Read returns the nodes and running pods of the named connected clusters,
// or of every connected cluster when names is empty. Clusters are read
// concurrently; the first failure fails the read.
func (m *Manager) Read(ctx context.Context, names []string) ([]cogs.NodeInfo, []cogs.PodInfo, error) {
	m.mu.RLock()
	var clients []*Client
	if len(names) == 0 {
		for _, c := range m.clients {
			clients = append(clients, c)
		}
	} else {
		for _, name := range names {
			if c, ok := m.clients[name]; ok {
				clients = append(clients, c)
			}
		}
	}
	m.mu.RUnlock()

	type clusterData struct {
		nodes []cogs.NodeInfo
		pods  []cogs.PodInfo
		err   error
	}
	results := make([]clusterData, len(clients))
	var wg sync.WaitGroup
	for i, client := range clients {
		wg.Go(func() {
			nodes, err := client.GetNodes(ctx)
			if err != nil {
				results[i].err = fmt.Errorf("getting nodes from %s: %w", client.Name(), err)
				return
			}
			pods, err := client.GetPods(ctx)
			if err != nil {
				results[i].err = fmt.Errorf("getting pods from %s: %w", client.Name(), err)
				return
			}
			results[i] = clusterData{nodes: nodes, pods: pods}
		})
	}
	wg.Wait()

	var allNodes []cogs.NodeInfo
	var allPods []cogs.PodInfo
	for _, result := range results {
		if result.err != nil {
			return nil, nil, result.err
		}
		allNodes = append(allNodes, result.nodes...)
		allPods = append(allPods, result.pods...)
	}
	return allNodes, allPods, nil
}
