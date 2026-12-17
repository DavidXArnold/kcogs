package costapi

import (
	"context"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

// clusterSource computes one cluster's costs the way /api/v1/costs does.
type clusterSource struct {
	provider    store.DataProvider
	calculator  *cogs.Calculator
	clusterName string
}

// NewSource computes the named cluster's costs with the default algorithm.
// Pods in every namespace take part, so a namespace or workload costs the
// same whichever objects are asked for.
func NewSource(provider store.DataProvider, calculator *cogs.Calculator, clusterName string) Source {
	return &clusterSource{provider: provider, calculator: calculator, clusterName: clusterName}
}

func (s *clusterSource) Costs(ctx context.Context) (store.Snapshot, *cogs.CalculationResult, error) {
	snapshot, err := s.provider.Snapshot(ctx, []string{s.clusterName})
	if err != nil {
		return snapshot, nil, err
	}
	result, err := s.calculator.Calculate(ctx, "", snapshot.Nodes, snapshot.Pods, cogs.AlgorithmParams{})
	return snapshot, result, err
}
