package pricing

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// Capacity is how a node's compute is bought, which decides its rate.
type Capacity string

const (
	CapacityOnDemand Capacity = "on-demand"
	CapacitySpot     Capacity = "spot"
	// CapacityFargate is EKS Fargate, billed by each pod's provisioned size.
	CapacityFargate Capacity = "fargate"
)

// IsFargate reports whether the node is an EKS Fargate virtual node.
func IsFargate(node *corev1.Node) bool {
	return node.Labels["eks.amazonaws.com/compute-type"] == "fargate"
}

// NodeCloud names the cloud whose public prices cover the node: EKS Fargate,
// or a Linux VM that ListPriceCloud covers. Every other node returns "".
func NodeCloud(node *corev1.Node) Cloud {
	if IsFargate(node) {
		return CloudAWS
	}
	return ListPriceCloud(node)
}

// ListPriceCloud names the cloud whose public Linux VM prices cover the node:
// an EC2 instance, an Azure VM that is not an AKS virtual node, or a GKE
// Standard VM without GPUs. The provider ID, not the instance-type label,
// says which cloud a node runs on, so a node is never priced on another
// cloud's list. EKS Fargate, GKE Autopilot, GPUs billed apart from their VM,
// Windows nodes, and every other node return "".
func ListPriceCloud(node *corev1.Node) Cloud {
	if node.Status.NodeInfo.OperatingSystem != "linux" {
		return ""
	}
	providerID := node.Spec.ProviderID
	switch {
	case strings.HasPrefix(providerID, "aws://") && !IsFargate(node):
		return CloudAWS
	case strings.HasPrefix(providerID, "azure://") && node.Labels["type"] != "virtual-kubelet":
		return CloudAzure
	case strings.HasPrefix(providerID, "gce://") && gkeStandardVMWithoutGPUs(node):
		return CloudGCP
	default:
		return ""
	}
}

// gkeStandardVMWithoutGPUs reports whether a GKE node is billed as its VM
// alone: Autopilot bills its pods' requests instead (Google marks its nodes
// with the gk3- name prefix), and attached GPUs are billed separately.
func gkeStandardVMWithoutGPUs(node *corev1.Node) bool {
	return !strings.HasPrefix(node.Name, "gk3-") && node.Labels["cloud.google.com/gke-accelerator"] == ""
}

// spotLabels are the labels that mark a node's VM as Spot capacity, with
// their Spot value: Karpenter (and AKS node auto-provisioning), EKS managed
// node groups, AKS node pools, and GKE (whose preemptible VMs are billed at
// Spot prices).
var spotLabels = map[string]string{
	"karpenter.sh/capacity-type":            "spot",
	"eks.amazonaws.com/capacityType":        "spot",
	"kubernetes.azure.com/scalesetpriority": "spot",
	"cloud.google.com/gke-spot":             "true",
	"cloud.google.com/gke-preemptible":      "true",
	"cloud.google.com/gke-provisioning":     "spot",
}

// NodeCapacity is how the node's compute is bought: Fargate, Spot when its
// platform labels it Spot, otherwise on demand. A Spot instance nothing
// labels is indistinguishable and counts as on demand. A node no price covers
// has no capacity.
func NodeCapacity(node *corev1.Node) Capacity {
	if IsFargate(node) {
		return CapacityFargate
	}
	if ListPriceCloud(node) == "" {
		return ""
	}
	for label, spot := range spotLabels {
		if strings.EqualFold(node.Labels[label], spot) {
			return CapacitySpot
		}
	}
	return CapacityOnDemand
}
