package costapi

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs/algorithms"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

func TestSourceComputesOneClusterWithTheDefaultAlgorithm(t *testing.T) {
	registry := cogs.NewRegistry()
	require.NoError(t, registry.Register(&algorithms.RequestBasedAlgorithm{}))
	data := store.NewMemoryStore()
	data.SetNodes([]cogs.NodeInfo{
		{Name: "a", ClusterName: "prod", HourlyCost: 1, Priced: true, CPUAlloc: 1000, MemAlloc: 1 << 30},
		{Name: "b", ClusterName: "staging", HourlyCost: 5, Priced: true, CPUAlloc: 1000, MemAlloc: 1 << 30},
	})
	data.SetPods([]cogs.PodInfo{
		{Name: "p", Namespace: "payments", ClusterName: "prod", NodeName: "a", WorkloadName: "api", WorkloadKind: "Deployment", CPURequest: 100, MemoryRequest: 1 << 20},
	})

	snapshot, result, err := NewSource(data, cogs.NewCalculator(registry), "prod").Costs(t.Context())
	require.NoError(t, err)
	require.Len(t, snapshot.Nodes, 1)
	require.Equal(t, cogs.AlgorithmRequestBased, result.AlgorithmID)
	require.InDelta(t, 1, float64(result.TotalCost), 1e-9, "staging is left out")
	require.InDelta(t, 1, float64(result.ClusterCosts["prod"].NamespaceCosts["payments"].TotalCost), 1e-9)
}

func TestSourceReportsCalculationErrors(t *testing.T) {
	data := store.NewMemoryStore()
	_, _, err := NewSource(data, cogs.NewCalculator(cogs.NewRegistry()), "prod").Costs(t.Context())
	require.Error(t, err, "no algorithm is registered")
}

type failingProvider struct{}

func (failingProvider) Snapshot(context.Context, []string) (store.Snapshot, error) {
	return store.Snapshot{}, errors.New("listing nodes: forbidden")
}

func TestSourceReportsReadErrors(t *testing.T) {
	_, _, err := NewSource(failingProvider{}, cogs.NewCalculator(cogs.NewRegistry()), "prod").Costs(t.Context())
	require.ErrorContains(t, err, "listing nodes: forbidden")
}
