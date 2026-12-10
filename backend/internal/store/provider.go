package store

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cluster"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/pricing"
)

// Snapshot is the priced nodes and running pods of a set of clusters.
type Snapshot struct {
	Nodes []cogs.NodeInfo
	Pods  []cogs.PodInfo
}

// DataProvider reads cluster data for cost calculation
type DataProvider interface {
	// Snapshot reads the clusters' nodes and running pods in every namespace,
	// with each node priced, or every connected cluster when clusters is
	// empty. Pods are never filtered by namespace here: a node's cost is
	// shared by all of its tenants.
	Snapshot(ctx context.Context, clusters []string) (Snapshot, error)
}

// Pricer prices nodes; pricing.Service is one.
type Pricer interface {
	VMRate(ctx context.Context, vm pricing.VM) (float64, error)
	FargateRates(ctx context.Context, region string) (pricing.FargateRates, error)
}

const (
	// pricingWait bounds how long a request waits on prices. A lookup still
	// running then (the first GCP catalog read, say) carries on, and its
	// nodes are reported as pending until a later request.
	pricingWait = 20 * time.Second
	// pricingConcurrency bounds the price lookups one request runs at once.
	pricingConcurrency = 8
)

// ClusterDataProvider implements DataProvider using the cluster manager
type ClusterDataProvider struct {
	manager *cluster.Manager
	pricer  Pricer
	// loggedFailures keys each cluster, cloud, and issue already logged, so
	// a failure is logged once rather than on every refresh.
	loggedFailures sync.Map
}

// NewClusterDataProvider creates a new cluster-backed data provider
func NewClusterDataProvider(manager *cluster.Manager, pricer Pricer) *ClusterDataProvider {
	return &ClusterDataProvider{manager: manager, pricer: pricer}
}

// Snapshot reads the selected clusters and prices their nodes.
func (p *ClusterDataProvider) Snapshot(ctx context.Context, clusters []string) (Snapshot, error) {
	nodes, pods, err := p.manager.Read(ctx, clusters)
	if err != nil {
		return Snapshot{}, err
	}
	priceNodes(ctx, p.pricer, nodes, pods, p.logFailure)
	return Snapshot{Nodes: nodes, Pods: pods}, nil
}

// logFailure logs a pricing failure's detail once per cluster, cloud, and
// issue. A price still loading or a node no price covers is not a failure.
func (p *ClusterDataProvider) logFailure(node *cogs.NodeInfo, err error) {
	issue := pricing.IssueOf(err)
	if issue == pricing.IssuePending {
		return
	}
	key := strings.Join([]string{node.ClusterName, node.Cloud, string(issue)}, "\x00")
	if _, logged := p.loggedFailures.LoadOrStore(key, struct{}{}); logged {
		return
	}
	slog.Warn("node pricing failed",
		"cluster", node.ClusterName, "cloud", node.Cloud, "issue", issue,
		"node", node.Name, "instanceType", node.InstanceType, "region", node.Region, "error", err)
}

// priceNodes sets each node's price, or the issue that left it unpriced. It
// looks up each distinct VM and Fargate region once, a few at a time, and
// waits at most pricingWait for them.
func priceNodes(ctx context.Context, pricer Pricer, nodes []cogs.NodeInfo, pods []cogs.PodInfo, logFailure func(*cogs.NodeInfo, error)) {
	ctx, cancel := context.WithTimeout(ctx, pricingWait)
	defer cancel()

	billed := fargateBilledSizes(pods)
	vms := make(map[pricing.VM]*lookup[float64])
	fargate := make(map[string]*lookup[pricing.FargateRates])
	for i := range nodes {
		node := &nodes[i]
		switch {
		case node.Cloud == "":
		case node.IsFargate:
			if node.Region != "" {
				fargate[node.Region] = &lookup[pricing.FargateRates]{}
			}
		case node.Region != "" && node.InstanceType != "":
			vms[nodeVM(node)] = &lookup[float64]{}
		}
	}

	limit := make(chan struct{}, pricingConcurrency)
	var wg sync.WaitGroup
	for vm, result := range vms {
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			result.value, result.err = pricer.VMRate(ctx, vm)
		})
	}
	for region, result := range fargate {
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			result.value, result.err = pricer.FargateRates(ctx, region)
		})
	}
	wg.Wait()

	for i := range nodes {
		node := &nodes[i]
		var err error
		switch {
		case node.Cloud == "":
			node.PricingIssue = string(pricing.IssueUnsupported)
			continue
		case node.Region == "":
			err = errors.Join(pricing.ErrRateMissing, errors.New("the node has no region label"))
		case node.IsFargate:
			err = priceFargateNode(node, billed[nodeKey(node.ClusterName, node.Name)], fargate[node.Region])
		case node.InstanceType == "":
			err = errors.Join(pricing.ErrRateMissing, errors.New("the node has no instance-type label"))
		default:
			result := vms[nodeVM(node)]
			node.HourlyCost, err = cogs.CostValue(result.value), result.err
		}
		if err != nil {
			node.HourlyCost = 0
			node.PricingIssue = string(pricing.IssueOf(err))
			logFailure(node, err)
			continue
		}
		node.Priced = true
	}
}

type lookup[T any] struct {
	value T
	err   error
}

// nodeVM is the VM a list-priced node runs on, which is also its price key.
// Only AWS Spot prices vary by availability zone, so every other VM leaves
// the zone out and identical nodes in different zones share one lookup.
func nodeVM(node *cogs.NodeInfo) pricing.VM {
	vm := pricing.VM{
		Cloud:        pricing.Cloud(node.Cloud),
		Region:       node.Region,
		InstanceType: node.InstanceType,
		Spot:         node.Capacity == string(pricing.CapacitySpot),
	}
	if vm.Spot && vm.Cloud == pricing.CloudAWS {
		vm.Zone = node.Zone
	}
	return vm
}

// billedSize is the CPU and memory AWS bills a Fargate node's pods for.
type billedSize struct {
	cpuMillicores int64
	memoryBytes   int64
	hasPods       bool
}

// fargateBilledSizes adds up, per node, the size each pod was provisioned
// at, or its requests when EKS has not annotated it.
func fargateBilledSizes(pods []cogs.PodInfo) map[string]billedSize {
	sizes := make(map[string]billedSize)
	for _, pod := range pods {
		key := nodeKey(pod.ClusterName, pod.NodeName)
		size := sizes[key]
		size.hasPods = true
		if pod.FargateCPU > 0 && pod.FargateMemory > 0 {
			size.cpuMillicores += pod.FargateCPU
			size.memoryBytes += pod.FargateMemory
		} else {
			size.cpuMillicores += pod.CPURequest
			size.memoryBytes += pod.MemoryRequest
		}
		sizes[key] = size
	}
	return sizes
}

// priceFargateNode prices a Fargate node from the size billed for its pods,
// and shows that size as the node's capacity, since the size Kubernetes
// reports for the node is not what AWS bills. A node without running pods
// costs nothing; one whose pods have no size has no price.
func priceFargateNode(node *cogs.NodeInfo, size billedSize, rates *lookup[pricing.FargateRates]) error {
	if !size.hasPods {
		node.HourlyCost, node.CPUCapacity, node.MemCapacity = 0, 0, 0
		return nil
	}
	if size.cpuMillicores <= 0 || size.memoryBytes <= 0 {
		return errors.Join(pricing.ErrRateMissing, errors.New("the Fargate pod has no provisioned size or requests"))
	}
	if rates.err != nil {
		return rates.err
	}
	node.CPUCapacity, node.MemCapacity = size.cpuMillicores, size.memoryBytes
	node.CPUAlloc, node.MemAlloc = size.cpuMillicores, size.memoryBytes
	cpu := rates.value.CPU * float64(size.cpuMillicores) / 1000
	memory := rates.value.Memory * float64(size.memoryBytes) / (1 << 30)
	node.HourlyCost = cogs.CostValue(cpu + memory)
	return nil
}

func nodeKey(clusterName, nodeName string) string {
	return clusterName + "/" + nodeName
}

// MemoryStore is an in-memory implementation of DataProvider whose nodes are
// already priced.
type MemoryStore struct {
	nodes []cogs.NodeInfo
	pods  []cogs.PodInfo
}

// NewMemoryStore creates a new in-memory store
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{}
}

// SetNodes sets the current node data
func (s *MemoryStore) SetNodes(nodes []cogs.NodeInfo) {
	s.nodes = nodes
}

// SetPods sets the current pod data
func (s *MemoryStore) SetPods(pods []cogs.PodInfo) {
	s.pods = pods
}

// Snapshot returns the stored nodes and pods, optionally filtered by cluster
func (s *MemoryStore) Snapshot(_ context.Context, clusters []string) (Snapshot, error) {
	if len(clusters) == 0 {
		return Snapshot{Nodes: s.nodes, Pods: s.pods}, nil
	}
	clusterSet := make(map[string]bool, len(clusters))
	for _, c := range clusters {
		clusterSet[c] = true
	}
	var result Snapshot
	for _, n := range s.nodes {
		if clusterSet[n.ClusterName] {
			result.Nodes = append(result.Nodes, n)
		}
	}
	for _, p := range s.pods {
		if clusterSet[p.ClusterName] {
			result.Pods = append(result.Pods, p)
		}
	}
	return result, nil
}
