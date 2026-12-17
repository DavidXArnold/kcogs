// Package v1alpha1 holds the cost.kcogs.io/v1alpha1 types kcogs serves as a
// Kubernetes aggregated API. They are read-only and computed on request, so
// there is no spec to set and nothing is stored.
package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

const (
	// GroupName is the API group.
	GroupName = "cost.kcogs.io"
	// Version is the API version.
	Version = "v1alpha1"
	// GroupVersion is the apiVersion of every object.
	GroupVersion = GroupName + "/" + Version
)

// CostStatus is what a cost object reports. Costs are strings with fixed
// decimals, so they read the same in YAML, JSON, and kubectl's columns.
type CostStatus struct {
	// HourlyCost is USD per hour, to four decimals. Empty for a node without
	// a price.
	HourlyCost string `json:"hourlyCost,omitempty"`
	// MonthlyCost is HourlyCost times 730, to two decimals.
	MonthlyCost string `json:"monthlyCost,omitempty"`
	Currency    string `json:"currency"`
	// Algorithm is how node costs were split among pods, such as
	// request-based.
	Algorithm string `json:"algorithm"`
	// PricedBy is where node prices came from: list (public list prices).
	PricedBy string `json:"pricedBy"`
	// ObservedAt is when the cost was computed.
	ObservedAt metav1.Time `json:"observedAt"`
}

// ClusterCost is the cost of the cluster kcogs runs in. Its name is the
// cluster's name in kcogs (KCOGS_CLUSTER_NAME).
type ClusterCost struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            ClusterCostStatus `json:"status"`
}

// ClusterCostStatus adds the cluster's size and idle cost.
type ClusterCostStatus struct {
	CostStatus `json:",inline"`
	// IdleHourlyCost is the part of HourlyCost no pod is charged for.
	IdleHourlyCost string `json:"idleHourlyCost"`
	Nodes          int    `json:"nodes"`
	// UnpricedNodes have no price and are left out of every cost.
	UnpricedNodes int `json:"unpricedNodes"`
	Pods          int `json:"pods"`
	Namespaces    int `json:"namespaces"`
}

// ClusterCostList is a list of ClusterCosts.
type ClusterCostList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ClusterCost `json:"items"`
}

// NamespaceCost is the cost of a namespace's pods. It lives in the namespace
// it describes and has the same name.
type NamespaceCost struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            NamespaceCostStatus `json:"status"`
}

// NamespaceCostStatus adds the namespace's pod and workload counts.
type NamespaceCostStatus struct {
	CostStatus `json:",inline"`
	Pods       int `json:"pods"`
	Workloads  int `json:"workloads"`
}

// NamespaceCostList is a list of NamespaceCosts.
type NamespaceCostList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NamespaceCost `json:"items"`
}

// WorkloadCost is the cost of a workload's pods: a Deployment, StatefulSet,
// DaemonSet, CronJob, Argo Rollout, or bare Pod. Its name is the workload's;
// when two workloads of different kinds in one namespace share a name, each
// is named <name>.<kind in lower case>.
type WorkloadCost struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              WorkloadCostSpec   `json:"spec"`
	Status            WorkloadCostStatus `json:"status"`
}

// WorkloadCostSpec identifies the workload.
type WorkloadCostSpec struct {
	// Kind is the workload's kind, such as Deployment.
	Kind string `json:"kind"`
	// Name is the workload's own name.
	Name string `json:"name"`
}

// WorkloadCostStatus adds the workload's pod count.
type WorkloadCostStatus struct {
	CostStatus `json:",inline"`
	Pods       int `json:"pods"`
}

// WorkloadCostList is a list of WorkloadCosts.
type WorkloadCostList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WorkloadCost `json:"items"`
}

// NodeCost is the price of a node. Its name is the node's.
type NodeCost struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              NodeCostSpec   `json:"spec"`
	Status            NodeCostStatus `json:"status"`
}

// NodeCostSpec describes the compute the node runs on.
type NodeCostSpec struct {
	InstanceType string `json:"instanceType,omitempty"`
	Region       string `json:"region,omitempty"`
	Zone         string `json:"zone,omitempty"`
	// Cloud is aws, azure, or gcp; empty when no cloud's prices cover the node.
	Cloud string `json:"cloud,omitempty"`
	// Capacity is on-demand, spot, or fargate.
	Capacity string `json:"capacity,omitempty"`
}

// NodeCostStatus adds whether the node is priced and why not.
type NodeCostStatus struct {
	CostStatus `json:",inline"`
	// Priced is false when the node has no price; it is then in no cost.
	Priced bool `json:"priced"`
	// PricingIssue says why an unpriced node has no price.
	PricingIssue string `json:"pricingIssue,omitempty"`
	Pods         int    `json:"pods"`
}

// NodeCostList is a list of NodeCosts.
type NodeCostList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NodeCost `json:"items"`
}
