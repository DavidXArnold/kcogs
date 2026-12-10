package cogs

import "time"

// CostValue represents a monetary cost (in USD)
type CostValue float64

// NodeInfo contains node information for cost calculation
type NodeInfo struct {
	Name         string
	ClusterName  string
	InstanceType string
	Region       string
	Zone         string
	// Cloud is the cloud whose public prices cover the node ("aws", "azure",
	// "gcp"), or "" when none do.
	Cloud string
	// Capacity is how the node's compute is bought: "on-demand", "spot", or
	// "fargate"; "" when no price covers the node.
	Capacity string
	// HourlyCost is the node's price in USD per hour. It means nothing unless
	// Priced is set: a node without a price is not a node that costs nothing.
	HourlyCost CostValue
	Priced     bool
	// PricingIssue says why an unpriced node has no price.
	PricingIssue string
	CPUCapacity  int64 // millicores
	MemCapacity  int64 // bytes
	CPUAlloc     int64 // millicores pods can request (node allocatable)
	MemAlloc     int64 // bytes pods can request (node allocatable)
	Labels       map[string]string
	IsFargate    bool // True if this is a Fargate virtual node
}

// PodInfo contains pod resource information
type PodInfo struct {
	Name          string
	Namespace     string
	ClusterName   string
	NodeName      string
	WorkloadName  string
	WorkloadKind  string // Deployment, StatefulSet, DaemonSet, etc.
	CPURequest    int64  // millicores
	MemoryRequest int64  // bytes
	CPUUsage      int64  // millicores (for usage-based algorithms)
	MemoryUsage   int64  // bytes (for usage-based algorithms)
	FargateCPU    int64  // millicores AWS provisioned on Fargate, 0 if unknown or not on Fargate
	FargateMemory int64  // bytes AWS provisioned on Fargate, 0 if unknown or not on Fargate
	Labels        map[string]string
}

// ClusterCost represents aggregated costs for a cluster
type ClusterCost struct {
	ClusterName string
	// TotalCost is the hourly cost of the cluster's priced nodes.
	TotalCost      CostValue
	IdleCost       CostValue // part of TotalCost not allocated to any pod
	NamespaceCosts map[string]*NamespaceCost
	NodeCount      int
	// UnpricedNodeCount counts nodes without a price. Their cost is unknown,
	// so it is in no total and their pods are in no cost row.
	UnpricedNodeCount int
	PodCount          int // running pods on every node, priced or not
}

// NamespaceCost represents aggregated costs for a namespace
type NamespaceCost struct {
	Namespace     string
	TotalCost     CostValue
	WorkloadCosts map[string]*WorkloadCost
}

// WorkloadCost represents costs for a workload (Deployment, etc.)
type WorkloadCost struct {
	Name      string
	Kind      string
	TotalCost CostValue
	Pods      []*PodCost
}

// PodCost represents the cost of a single pod
type PodCost struct {
	Name       string
	Cost       CostValue
	CPURequest int64
	MemRequest int64
	CPUUsage   int64
	MemUsage   int64
}

// CalculationInput contains all data needed for cost calculation
type CalculationInput struct {
	Nodes     []NodeInfo
	Pods      []PodInfo
	Params    AlgorithmParams
	Timestamp time.Time
}

// CalculationResult contains the output of a cost calculation
type CalculationResult struct {
	AlgorithmID  AlgorithmID
	Timestamp    time.Time
	TotalCost    CostValue
	ClusterCosts map[string]*ClusterCost
	Params       AlgorithmParams
}

// AlgorithmInfo provides metadata about an algorithm
type AlgorithmInfo struct {
	ID            AlgorithmID     `json:"id"`
	Name          string          `json:"name"`
	Description   string          `json:"description"`
	DefaultParams AlgorithmParams `json:"defaultParams"`
	IsDefault     bool            `json:"isDefault"`
}
