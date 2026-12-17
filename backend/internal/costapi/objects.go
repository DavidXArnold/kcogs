// Package costapi serves cost.kcogs.io/v1alpha1, the read-only Kubernetes
// aggregated API for the cluster kcogs runs in.
package costapi

import (
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/johnjeffers/infra-utilities/kcogs/backend/internal/apis/cost/v1alpha1"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

// hoursPerMonth turns an hourly cost into a monthly one, as the UI does.
const hoursPerMonth = 730

// pricedBy is where every price comes from until custom pricing exists.
const pricedBy = "list"

// costs holds the objects one calculation produces, for one cluster.
type costs struct {
	cluster    costv1alpha1.ClusterCost
	namespaces []costv1alpha1.NamespaceCost
	workloads  []costv1alpha1.WorkloadCost
	nodes      []costv1alpha1.NodeCost
}

func hourly(cost cogs.CostValue) string {
	return fmt.Sprintf("%.4f", float64(cost))
}

func monthly(cost cogs.CostValue) string {
	return fmt.Sprintf("%.2f", float64(cost)*hoursPerMonth)
}

func typeMeta(kind string) metav1.TypeMeta {
	return metav1.TypeMeta{APIVersion: costv1alpha1.GroupVersion, Kind: kind}
}

// buildCosts turns a calculation for one cluster into API objects, sorted by
// namespace and name.
func buildCosts(clusterName string, snapshot store.Snapshot, result *cogs.CalculationResult) costs {
	observed := metav1.NewTime(result.Timestamp)
	status := func(cost cogs.CostValue) costv1alpha1.CostStatus {
		return costv1alpha1.CostStatus{
			HourlyCost:  hourly(cost),
			MonthlyCost: monthly(cost),
			Currency:    "USD",
			Algorithm:   string(result.AlgorithmID),
			PricedBy:    pricedBy,
			ObservedAt:  observed,
		}
	}

	var out costs
	cc := result.ClusterCosts[clusterName]
	if cc == nil {
		// No priced or unpriced nodes were read: an empty cluster
		cc = &cogs.ClusterCost{ClusterName: clusterName, NamespaceCosts: map[string]*cogs.NamespaceCost{}}
	}
	out.cluster = costv1alpha1.ClusterCost{
		TypeMeta:   typeMeta("ClusterCost"),
		ObjectMeta: metav1.ObjectMeta{Name: clusterName},
		Status: costv1alpha1.ClusterCostStatus{
			CostStatus:     status(cc.TotalCost),
			IdleHourlyCost: hourly(cc.IdleCost),
			Nodes:          cc.NodeCount,
			UnpricedNodes:  cc.UnpricedNodeCount,
			Pods:           cc.PodCount,
			Namespaces:     len(cc.NamespaceCosts),
		},
	}

	for nsName, nc := range cc.NamespaceCosts {
		pods := 0
		for _, wc := range nc.WorkloadCosts {
			pods += len(wc.Pods)
		}
		out.namespaces = append(out.namespaces, costv1alpha1.NamespaceCost{
			TypeMeta:   typeMeta("NamespaceCost"),
			ObjectMeta: metav1.ObjectMeta{Name: nsName, Namespace: nsName},
			Status: costv1alpha1.NamespaceCostStatus{
				CostStatus: status(nc.TotalCost),
				Pods:       pods,
				Workloads:  len(nc.WorkloadCosts),
			},
		})
		out.workloads = append(out.workloads, workloadCosts(nsName, nc, status)...)
	}

	podsByNode := make(map[string]int)
	for _, pod := range snapshot.Pods {
		if pod.ClusterName == clusterName {
			podsByNode[pod.NodeName]++
		}
	}
	for _, node := range snapshot.Nodes {
		if node.ClusterName != clusterName {
			continue
		}
		nodeStatus := costv1alpha1.NodeCostStatus{
			CostStatus:   status(node.HourlyCost),
			Priced:       node.Priced,
			PricingIssue: node.PricingIssue,
			Pods:         podsByNode[node.Name],
		}
		if !node.Priced {
			// An unknown price is not a zero price
			nodeStatus.HourlyCost, nodeStatus.MonthlyCost = "", ""
		}
		instanceType := node.InstanceType
		if node.IsFargate {
			instanceType = "Fargate"
		}
		out.nodes = append(out.nodes, costv1alpha1.NodeCost{
			TypeMeta:   typeMeta("NodeCost"),
			ObjectMeta: metav1.ObjectMeta{Name: node.Name},
			Spec: costv1alpha1.NodeCostSpec{
				InstanceType: instanceType,
				Region:       node.Region,
				Zone:         node.Zone,
				Cloud:        node.Cloud,
				Capacity:     node.Capacity,
			},
			Status: nodeStatus,
		})
	}

	slices.SortFunc(out.namespaces, func(a, b costv1alpha1.NamespaceCost) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(out.workloads, func(a, b costv1alpha1.WorkloadCost) int {
		if c := strings.Compare(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	slices.SortFunc(out.nodes, func(a, b costv1alpha1.NodeCost) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// internalKinds are workload kinds kcogs keeps out of cost rows.
var internalKinds = map[string]bool{"AutoscalingListener": true}

// workloadCosts names a namespace's workloads. Two workloads of different
// kinds can share a name, and object names must be unique, so a shared name
// becomes <name>.<kind in lower case> for each of them.
func workloadCosts(namespace string, nc *cogs.NamespaceCost, status func(cogs.CostValue) costv1alpha1.CostStatus) []costv1alpha1.WorkloadCost {
	kindsByName := make(map[string]int)
	for _, wc := range nc.WorkloadCosts {
		if !internalKinds[wc.Kind] {
			kindsByName[wc.Name]++
		}
	}
	var out []costv1alpha1.WorkloadCost
	for _, wc := range nc.WorkloadCosts {
		if internalKinds[wc.Kind] {
			continue
		}
		name := wc.Name
		if kindsByName[wc.Name] > 1 {
			name = wc.Name + "." + strings.ToLower(wc.Kind)
		}
		out = append(out, costv1alpha1.WorkloadCost{
			TypeMeta:   typeMeta("WorkloadCost"),
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec:       costv1alpha1.WorkloadCostSpec{Kind: wc.Kind, Name: wc.Name},
			Status: costv1alpha1.WorkloadCostStatus{
				CostStatus: status(wc.TotalCost),
				Pods:       len(wc.Pods),
			},
		})
	}
	return out
}
