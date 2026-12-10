package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs/algorithms"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

func costsHandler(t *testing.T) *CostsHandler {
	t.Helper()
	registry := cogs.NewRegistry()
	require.NoError(t, registry.Register(&algorithms.RequestBasedAlgorithm{}))
	data := store.NewMemoryStore()
	data.SetNodes([]cogs.NodeInfo{
		{Name: "a", ClusterName: "prod", Cloud: "aws", Region: "us-east-1", HourlyCost: 1, Priced: true, CPUAlloc: 4000, MemAlloc: 4 << 30},
		{Name: "b", ClusterName: "prod", Cloud: "gcp", Region: "us-central1", PricingIssue: "unconfigured"},
	})
	data.SetPods([]cogs.PodInfo{
		{Name: "web", Namespace: "shop", ClusterName: "prod", NodeName: "a", WorkloadName: "web", WorkloadKind: "Deployment", CPURequest: 1000, MemoryRequest: 1 << 30},
		{Name: "db", Namespace: "data", ClusterName: "prod", NodeName: "a", WorkloadName: "db", WorkloadKind: "StatefulSet", CPURequest: 3000, MemoryRequest: 3 << 30},
		{Name: "batch", Namespace: "jobs", ClusterName: "prod", NodeName: "b", WorkloadName: "batch", WorkloadKind: "Job", CPURequest: 1000, MemoryRequest: 1 << 30},
	})
	return NewCostsHandler(cogs.NewCalculator(registry), data)
}

func getCosts(t *testing.T, handler *CostsHandler, query string) CostResponse {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.GetCosts(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/costs?"+query, nil))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var resp CostResponse
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&resp))
	return resp
}

// A namespace filter picks the rows to show, not the pods sharing a node:
// a namespace costs the same filtered or not.
func TestNamespaceFilterDoesNotChangeANamespacesCost(t *testing.T) {
	handler := costsHandler(t)
	all := getCosts(t, handler, "")
	filtered := getCosts(t, handler, "namespace=shop")

	cost := func(resp CostResponse, namespace string) float64 {
		for _, ns := range resp.Namespaces {
			if ns.Namespace == namespace {
				return ns.TotalCost
			}
		}
		t.Fatalf("no row for namespace %s", namespace)
		return 0
	}
	require.InDelta(t, 0.25, cost(all, "shop"), 1e-12)
	require.InDelta(t, 0.25, cost(filtered, "shop"), 1e-12)
	require.Len(t, filtered.Namespaces, 1)
	require.Len(t, filtered.Workloads, 1)
}

// An unpriced node's cost is null, not zero, and the response says how many
// nodes have no price and why.
func TestUnpricedNodesAreReportedNotZeroed(t *testing.T) {
	resp := getCosts(t, costsHandler(t), "")

	require.InDelta(t, 1, resp.TotalCost, 1e-12)
	require.Equal(t, 1, resp.UnpricedNodes)
	require.Equal(t, []PricingIssueDTO{{Cluster: "prod", Cloud: "gcp", Issue: "unconfigured", NodeCount: 1}}, resp.PricingIssues)
	require.False(t, resp.PricingPending)
	for _, node := range resp.Nodes {
		if node.Name == "b" {
			require.Nil(t, node.HourlyCost)
		} else {
			require.NotNil(t, node.HourlyCost)
		}
	}
	require.Len(t, resp.Clusters, 1)
	require.Equal(t, 1, resp.Clusters[0].UnpricedNodeCount)
	require.Equal(t, 3, resp.Clusters[0].PodCount)
	require.Equal(t, []string{"aws", "gcp"}, resp.Clusters[0].Clouds)
}
