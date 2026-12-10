package cogs

import (
	"context"
	"fmt"
	"math"
	"time"
)

// Calculator orchestrates cost calculations using the algorithm registry
type Calculator struct {
	registry *Registry
}

// NewCalculator creates a new calculator with the given registry
func NewCalculator(registry *Registry) *Calculator {
	return &Calculator{
		registry: registry,
	}
}

// Calculate computes costs using the specified algorithm (or default if empty)
func (c *Calculator) Calculate(ctx context.Context, algorithmID AlgorithmID, nodes []NodeInfo, pods []PodInfo, params AlgorithmParams) (*CalculationResult, error) {
	var alg Algorithm
	var err error

	if algorithmID == "" {
		alg = c.registry.GetDefault()
		if alg == nil {
			return nil, fmt.Errorf("no default algorithm configured")
		}
	} else {
		alg, err = c.registry.Get(algorithmID)
		if err != nil {
			return nil, fmt.Errorf("getting algorithm: %w", err)
		}
	}

	// Validate params
	if err := alg.ValidateParams(params); err != nil {
		return nil, fmt.Errorf("invalid params for algorithm %s: %w", alg.ID(), err)
	}

	if err := validateInput(nodes, pods); err != nil {
		return nil, err
	}

	input := CalculationInput{
		Nodes:     nodes,
		Pods:      pods,
		Params:    params,
		Timestamp: time.Now(),
	}

	return alg.Calculate(ctx, input)
}

// ListAlgorithms returns all available algorithms
func (c *Calculator) ListAlgorithms() []AlgorithmInfo {
	return c.registry.List()
}

// GetAlgorithm returns a specific algorithm by ID
func (c *Calculator) GetAlgorithm(id AlgorithmID) (Algorithm, error) {
	return c.registry.Get(id)
}

// validateInput rejects inputs that would produce misleading totals rather
// than allocate them: duplicate nodes or pods, which would be counted twice,
// and invalid prices or requests.
func validateInput(nodes []NodeInfo, pods []PodInfo) error {
	seenNodes := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		key := node.ClusterName + "/" + node.Name
		if _, ok := seenNodes[key]; ok {
			return fmt.Errorf("duplicate node %s", key)
		}
		seenNodes[key] = struct{}{}
		cost := float64(node.HourlyCost)
		if node.Priced && (cost < 0 || math.IsNaN(cost) || math.IsInf(cost, 0)) {
			return fmt.Errorf("invalid hourly price for node %s", key)
		}
	}
	seenPods := make(map[string]struct{}, len(pods))
	for _, pod := range pods {
		key := pod.ClusterName + "/" + pod.Namespace + "/" + pod.Name
		if _, ok := seenPods[key]; ok {
			return fmt.Errorf("duplicate pod %s", key)
		}
		seenPods[key] = struct{}{}
		if pod.CPURequest < 0 || pod.MemoryRequest < 0 {
			return fmt.Errorf("pod %s has negative resource requests", key)
		}
	}
	return nil
}
