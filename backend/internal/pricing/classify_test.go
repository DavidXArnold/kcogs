package pricing

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func testNode(name, providerID, os string, labels map[string]string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec:       corev1.NodeSpec{ProviderID: providerID},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: os}},
	}
}

// The provider ID, not the instance-type label, decides which cloud's list
// prices a node: an Azure or GKE node is never looked up in AWS's price list.
func TestNodeCloudAndCapacity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		node     *corev1.Node
		cloud    Cloud
		capacity Capacity
	}{
		{"EC2", testNode("ip-10-0-0-1", "aws:///us-east-1a/i-0abc", "linux", nil), CloudAWS, CapacityOnDemand},
		{"EC2 Spot from Karpenter", testNode("ip-10-0-0-2", "aws:///us-east-1a/i-0abc", "linux", map[string]string{"karpenter.sh/capacity-type": "spot"}), CloudAWS, CapacitySpot},
		{"EC2 Spot from a managed node group", testNode("ip-10-0-0-3", "aws:///us-east-1a/i-0abc", "linux", map[string]string{"eks.amazonaws.com/capacityType": "SPOT"}), CloudAWS, CapacitySpot},
		{"EKS Fargate", testNode("fargate-ip-10-0-0-4", "aws:///us-east-1a/abc/fargate-ip-10-0-0-4", "linux", map[string]string{"eks.amazonaws.com/compute-type": "fargate"}), CloudAWS, CapacityFargate},
		{"Windows EC2", testNode("ip-10-0-0-5", "aws:///us-east-1a/i-0abc", "windows", nil), "", ""},
		{"AKS", testNode("aks-pool-1", "azure:///subscriptions/x/vm/0", "linux", nil), CloudAzure, CapacityOnDemand},
		{"AKS Spot", testNode("aks-spot-1", "azure:///subscriptions/x/vm/0", "linux", map[string]string{"kubernetes.azure.com/scalesetpriority": "spot"}), CloudAzure, CapacitySpot},
		{"AKS virtual node", testNode("virtual-node-aci", "azure:///subscriptions/x/aci", "linux", map[string]string{"type": "virtual-kubelet"}), "", ""},
		{"GKE Standard", testNode("gke-pool-1", "gce://project/us-central1-a/gke-pool-1", "linux", nil), CloudGCP, CapacityOnDemand},
		{"GKE Spot", testNode("gke-spot-1", "gce://project/us-central1-a/gke-spot-1", "linux", map[string]string{"cloud.google.com/gke-spot": "true"}), CloudGCP, CapacitySpot},
		{"GKE preemptible", testNode("gke-pre-1", "gce://project/us-central1-a/gke-pre-1", "linux", map[string]string{"cloud.google.com/gke-preemptible": "true"}), CloudGCP, CapacitySpot},
		{"GKE Autopilot", testNode("gk3-autopilot-1", "gce://project/us-central1-a/gk3-autopilot-1", "linux", nil), "", ""},
		{"GKE with GPUs", testNode("gke-gpu-1", "gce://project/us-central1-a/gke-gpu-1", "linux", map[string]string{"cloud.google.com/gke-accelerator": "nvidia-l4"}), "", ""},
		{"kind", testNode("kind-control-plane", "kind://docker/kind/kind-control-plane", "linux", nil), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.cloud, NodeCloud(tc.node))
			require.Equal(t, tc.capacity, NodeCapacity(tc.node))
		})
	}
}
