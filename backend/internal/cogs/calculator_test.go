package cogs

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// The calculator refuses inputs that would produce misleading totals.
func TestValidateInputRejectsMisleadingInputs(t *testing.T) {
	node := NodeInfo{Name: "a", ClusterName: "prod", HourlyCost: 1, Priced: true}
	pod := PodInfo{Name: "web", Namespace: "shop", ClusterName: "prod", NodeName: "a"}

	require.NoError(t, validateInput([]NodeInfo{node}, []PodInfo{pod}))
	require.ErrorContains(t, validateInput([]NodeInfo{node, node}, nil), "duplicate node")
	require.ErrorContains(t, validateInput([]NodeInfo{node}, []PodInfo{pod, pod}), "duplicate pod")

	invalid := node
	invalid.HourlyCost = CostValue(math.NaN())
	require.ErrorContains(t, validateInput([]NodeInfo{invalid}, nil), "invalid hourly price")
	invalid.Priced = false
	require.NoError(t, validateInput([]NodeInfo{invalid}, nil), "an unpriced node's cost is ignored")

	negative := pod
	negative.CPURequest = -1
	require.ErrorContains(t, validateInput(nil, []PodInfo{negative}), "negative")
}
