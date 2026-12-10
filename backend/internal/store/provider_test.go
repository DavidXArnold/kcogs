package store

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/pricing"
)

// fakePricer prices VMs from a table and records each lookup.
type fakePricer struct {
	mu      sync.Mutex
	vms     map[pricing.VM]float64
	vmErr   map[pricing.VM]error
	fargate pricing.FargateRates
	looked  []pricing.VM
}

func (f *fakePricer) VMRate(_ context.Context, vm pricing.VM) (float64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looked = append(f.looked, vm)
	if err := f.vmErr[vm]; err != nil {
		return 0, err
	}
	rate, ok := f.vms[vm]
	if !ok {
		return 0, pricing.ErrRateMissing
	}
	return rate, nil
}

func (f *fakePricer) FargateRates(context.Context, string) (pricing.FargateRates, error) {
	return f.fargate, nil
}

func node(name, cloud, capacity, instanceType string) cogs.NodeInfo {
	return cogs.NodeInfo{
		Name: name, ClusterName: "prod", Cloud: cloud, Capacity: capacity,
		InstanceType: instanceType, Region: "us-east-1", Zone: "us-east-1a",
	}
}

func byName(nodes []cogs.NodeInfo) map[string]cogs.NodeInfo {
	result := make(map[string]cogs.NodeInfo, len(nodes))
	for _, n := range nodes {
		result[n.Name] = n
	}
	return result
}

// Identical VMs share one lookup, and only AWS Spot prices are looked up by
// zone. A node no price covers, or without the labels a lookup needs, has no
// price and says why rather than costing nothing.
func TestPriceNodesLooksUpEachVMOnceAndKeepsUnknownPricesUnknown(t *testing.T) {
	onDemand := pricing.VM{Cloud: pricing.CloudAWS, Region: "us-east-1", InstanceType: "m5.large"}
	spot := pricing.VM{Cloud: pricing.CloudAWS, Region: "us-east-1", Zone: "us-east-1a", InstanceType: "m5.large", Spot: true}
	azure := pricing.VM{Cloud: pricing.CloudAzure, Region: "us-east-1", InstanceType: "Standard_D4s_v3"}
	pricer := &fakePricer{
		vms:   map[pricing.VM]float64{onDemand: 0.096, spot: 0.035},
		vmErr: map[pricing.VM]error{azure: errors.Join(pricing.ErrAccessDenied, errors.New("denied"))},
	}
	nodes := []cogs.NodeInfo{
		node("a", "aws", "on-demand", "m5.large"),
		node("b", "aws", "on-demand", "m5.large"),
		node("c", "aws", "spot", "m5.large"),
		node("d", "azure", "on-demand", "Standard_D4s_v3"),
		node("e", "", "", "m5.large"),
		node("f", "aws", "on-demand", ""),
	}
	var logged []string
	priceNodes(t.Context(), pricer, nodes, nil, func(n *cogs.NodeInfo, _ error) { logged = append(logged, n.Name) })

	got := byName(nodes)
	require.True(t, got["a"].Priced)
	require.Equal(t, cogs.CostValue(0.096), got["a"].HourlyCost)
	require.Equal(t, cogs.CostValue(0.096), got["b"].HourlyCost)
	require.Equal(t, cogs.CostValue(0.035), got["c"].HourlyCost)
	require.False(t, got["d"].Priced)
	require.Equal(t, "access-denied", got["d"].PricingIssue)
	require.False(t, got["e"].Priced)
	require.Equal(t, "unsupported", got["e"].PricingIssue)
	require.False(t, got["f"].Priced)
	require.Equal(t, "rate-missing", got["f"].PricingIssue)
	require.ElementsMatch(t, []pricing.VM{onDemand, spot, azure}, pricer.looked, "one lookup per distinct VM")
	require.ElementsMatch(t, []string{"d", "f"}, logged, "an unsupported node is not a failure")
}

// A Fargate node costs what AWS bills its pod: the provisioned size when EKS
// annotated it, else the pod's requests. A node without pods costs nothing;
// one whose pod has no size at all has no price.
func TestPriceNodesBillsFargateByProvisionedSize(t *testing.T) {
	pricer := &fakePricer{fargate: pricing.FargateRates{CPU: 0.04, Memory: 0.004}}
	fargate := func(name string) cogs.NodeInfo {
		n := node(name, "aws", "fargate", "")
		n.IsFargate = true
		n.CPUCapacity, n.MemCapacity = 2000, 4<<30
		return n
	}
	nodes := []cogs.NodeInfo{fargate("annotated"), fargate("requests"), fargate("empty"), fargate("sizeless")}
	pods := []cogs.PodInfo{
		{ClusterName: "prod", NodeName: "annotated", CPURequest: 100, MemoryRequest: 128 << 20, FargateCPU: 250, FargateMemory: 512 << 20},
		{ClusterName: "prod", NodeName: "requests", CPURequest: 1000, MemoryRequest: 2 << 30},
		{ClusterName: "prod", NodeName: "sizeless"},
	}
	priceNodes(t.Context(), pricer, nodes, pods, func(*cogs.NodeInfo, error) {})

	got := byName(nodes)
	require.InDelta(t, 0.25*0.04+0.5*0.004, float64(got["annotated"].HourlyCost), 1e-12)
	require.Equal(t, int64(250), got["annotated"].CPUCapacity, "the billed size replaces the node's reported size")
	require.InDelta(t, 1*0.04+2*0.004, float64(got["requests"].HourlyCost), 1e-12)
	require.True(t, got["empty"].Priced)
	require.Zero(t, got["empty"].HourlyCost)
	require.False(t, got["sizeless"].Priced)
	require.Equal(t, "rate-missing", got["sizeless"].PricingIssue)
}

// A price still loading leaves its nodes pending, not failed.
func TestPriceNodesReportsPricesStillLoadingAsPending(t *testing.T) {
	vm := pricing.VM{Cloud: pricing.CloudGCP, Region: "us-east-1", InstanceType: "n2-standard-4"}
	pricer := &fakePricer{vmErr: map[pricing.VM]error{vm: errors.Join(pricing.ErrPricesLoading, context.DeadlineExceeded)}}
	nodes := []cogs.NodeInfo{node("g", "gcp", "on-demand", "n2-standard-4")}
	priceNodes(t.Context(), pricer, nodes, nil, func(*cogs.NodeInfo, error) {})
	require.False(t, nodes[0].Priced)
	require.Equal(t, "pending", nodes[0].PricingIssue)
}
