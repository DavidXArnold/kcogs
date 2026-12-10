package algorithms

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
)

const gib = 1 << 30

func pricedNode(name string, cost float64) cogs.NodeInfo {
	return cogs.NodeInfo{
		Name: name, ClusterName: "prod", HourlyCost: cogs.CostValue(cost), Priced: true,
		CPUAlloc: 4000, MemAlloc: 16 * gib,
	}
}

func pod(name, namespace, nodeName string, cpu, memory int64) cogs.PodInfo {
	return cogs.PodInfo{
		Name: name, Namespace: namespace, ClusterName: "prod", NodeName: nodeName,
		WorkloadName: name, WorkloadKind: "Deployment", CPURequest: cpu, MemoryRequest: memory,
	}
}

func calculate(t *testing.T, algorithm cogs.Algorithm, nodes []cogs.NodeInfo, pods []cogs.PodInfo) *cogs.ClusterCost {
	t.Helper()
	result, err := algorithm.Calculate(t.Context(), cogs.CalculationInput{Nodes: nodes, Pods: pods})
	require.NoError(t, err)
	return result.ClusterCosts["prod"]
}

// Request-based allocation charges a node's whole cost to its pods, so only
// a node without pods is idle.
func TestRequestBasedChargesTheWholeNode(t *testing.T) {
	cluster := calculate(t, &RequestBasedAlgorithm{},
		[]cogs.NodeInfo{pricedNode("a", 1), pricedNode("empty", 0.5)},
		[]cogs.PodInfo{pod("web", "shop", "a", 1000, 4*gib), pod("db", "data", "a", 3000, 12*gib)})

	require.InDelta(t, 1.5, float64(cluster.TotalCost), 1e-12)
	require.InDelta(t, 0.25, float64(cluster.NamespaceCosts["shop"].TotalCost), 1e-12)
	require.InDelta(t, 0.75, float64(cluster.NamespaceCosts["data"].TotalCost), 1e-12)
	require.InDelta(t, 0.5, float64(cluster.IdleCost), 1e-12)
}

// Capacity-based allocation charges each pod its share of allocatable
// capacity and reports the rest as idle.
func TestCapacityBasedReportsUnrequestedCapacityAsIdle(t *testing.T) {
	cluster := calculate(t, &CapacityBasedAlgorithm{},
		[]cogs.NodeInfo{pricedNode("a", 1)},
		[]cogs.PodInfo{pod("web", "shop", "a", 1000, 4*gib)})

	require.InDelta(t, 0.25, float64(cluster.NamespaceCosts["shop"].TotalCost), 1e-12)
	require.InDelta(t, 0.75, float64(cluster.IdleCost), 1e-12)
}

// A node without a price is not a free node: it is in no total, its pods are
// in no cost row, and it is counted as unpriced.
func TestUnpricedNodesStayOutOfEveryTotal(t *testing.T) {
	unpriced := cogs.NodeInfo{Name: "b", ClusterName: "prod", PricingIssue: "credentials"}
	for _, algorithm := range []cogs.Algorithm{&RequestBasedAlgorithm{}, &CapacityBasedAlgorithm{}} {
		cluster := calculate(t, algorithm,
			[]cogs.NodeInfo{pricedNode("a", 1), unpriced},
			[]cogs.PodInfo{pod("web", "shop", "a", 4000, 16*gib), pod("batch", "jobs", "b", 1000, gib)})

		require.InDelta(t, 1, float64(cluster.TotalCost), 1e-12, algorithm.ID())
		require.Zero(t, cluster.IdleCost, algorithm.ID())
		require.Equal(t, 2, cluster.NodeCount)
		require.Equal(t, 1, cluster.UnpricedNodeCount)
		require.Equal(t, 2, cluster.PodCount, "pods on unpriced nodes are still counted")
		require.NotContains(t, cluster.NamespaceCosts, "jobs", "a pod with an unknown cost has no cost row")
	}
}

// Fargate pods pay their node's whole billed size in both modes.
func TestFargatePodsPayTheirWholeNode(t *testing.T) {
	fargate := pricedNode("fargate-ip-1", 0.012)
	fargate.IsFargate = true
	cluster := calculate(t, &CapacityBasedAlgorithm{},
		[]cogs.NodeInfo{fargate}, []cogs.PodInfo{pod("api", "shop", "fargate-ip-1", 100, 128<<20)})
	require.InDelta(t, 0.012, float64(cluster.NamespaceCosts["shop"].TotalCost), 1e-12)
	require.Zero(t, cluster.IdleCost)
}
