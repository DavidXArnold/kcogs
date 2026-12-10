package cluster

import (
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
)

func controller(apiVersion, kind, name string) []metav1.OwnerReference {
	isController := true
	return []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: name, Controller: &isController}}
}

func runningPod(name string, owners []metav1.OwnerReference, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", OwnerReferences: owners, Labels: labels},
		Spec: corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{
			Name: "app", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi"),
			}},
		}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func workloads(pods []cogs.PodInfo) map[string][2]string {
	result := make(map[string][2]string, len(pods))
	for _, pod := range pods {
		result[pod.Name] = [2]string{pod.WorkloadKind, pod.WorkloadName}
	}
	return result
}

// A pod's cost counts toward the workload people know: a ReplicaSet's
// Deployment (or Argo Rollout), a Job's CronJob, or else its controller.
func TestGetPodsAttributesPodsToTheirWorkloads(t *testing.T) {
	objects := []runtime.Object{
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-7c9d8", Namespace: "shop", OwnerReferences: controller("apps/v1", "Deployment", "web")}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "canary-5f6b7", Namespace: "shop", OwnerReferences: controller("argoproj.io/v1alpha1", "Rollout", "canary")}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "bare-rs", Namespace: "shop"}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "nightly-2912", Namespace: "shop", OwnerReferences: controller("batch/v1", "CronJob", "nightly")}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "migrate", Namespace: "shop"}},
		runningPod("web-7c9d8-x", controller("apps/v1", "ReplicaSet", "web-7c9d8"), nil),
		runningPod("canary-5f6b7-x", controller("apps/v1", "ReplicaSet", "canary-5f6b7"), nil),
		runningPod("bare-rs-x", controller("apps/v1", "ReplicaSet", "bare-rs"), nil),
		runningPod("nightly-2912-x", controller("batch/v1", "Job", "nightly-2912"), nil),
		runningPod("migrate-x", controller("batch/v1", "Job", "migrate"), nil),
		runningPod("agent-x", controller("apps/v1", "DaemonSet", "agent"), nil),
		runningPod("debug", nil, nil),
	}
	pending := runningPod("pending", nil, nil)
	pending.Status.Phase = corev1.PodPending
	objects = append(objects, pending)

	client := &Client{name: "prod", clientset: fake.NewClientset(objects...)}
	pods, err := client.GetPods(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string][2]string{
		"web-7c9d8-x":    {"Deployment", "web"},
		"canary-5f6b7-x": {"Rollout", "canary"},
		"bare-rs-x":      {"ReplicaSet", "bare-rs"},
		"nightly-2912-x": {"CronJob", "nightly"},
		"migrate-x":      {"Job", "migrate"},
		"agent-x":        {"DaemonSet", "agent"},
		"debug":          {"Pod", "debug"},
	}, workloads(pods), "pending pods are left out")
}

// Without permission to list ReplicaSets, a pod is attributed to a
// Deployment only when its ReplicaSet's name ends in the pod's own
// template hash, and to its controller otherwise.
func TestGetPodsFallsBackToPodLabelsWithoutOwnerAccess(t *testing.T) {
	clientset := fake.NewClientset(
		runningPod("web-7c9d8-x", controller("apps/v1", "ReplicaSet", "web-7c9d8"), map[string]string{"pod-template-hash": "7c9d8"}),
		runningPod("other-x", controller("apps/v1", "ReplicaSet", "other-v2"), nil),
		runningPod("nightly-2912-x", controller("batch/v1", "Job", "nightly-2912"), nil),
	)
	for _, resource := range []string{"replicasets", "jobs"} {
		clientset.PrependReactor("list", resource, func(action k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: resource}, "", nil)
		})
	}

	pods, err := (&Client{name: "prod", clientset: clientset}).GetPods(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string][2]string{
		"web-7c9d8-x":    {"Deployment", "web"},
		"other-x":        {"ReplicaSet", "other-v2"},
		"nightly-2912-x": {"Job", "nightly-2912"},
	}, workloads(pods))
}

// Requests are counted the way the scheduler counts them, including native
// sidecars and pod overhead.
func TestGetPodsCountsRequestsLikeTheScheduler(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	pod := runningPod("web", nil, nil)
	pod.Spec.InitContainers = []corev1.Container{{
		Name: "proxy", RestartPolicy: &always,
		Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m")}},
	}}
	pod.Spec.Overhead = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m")}

	pods, err := (&Client{name: "prod", clientset: fake.NewClientset(pod)}).GetPods(t.Context())
	require.NoError(t, err)
	require.Len(t, pods, 1)
	require.Equal(t, int64(160), pods[0].CPURequest)
	require.Equal(t, int64(128<<20), pods[0].MemoryRequest)
}

func TestParseFargateCapacity(t *testing.T) {
	cpu, memory := parseFargateCapacity("0.25vCPU 0.5GB")
	require.Equal(t, int64(250), cpu)
	require.Equal(t, int64(512<<20), memory)
	for _, value := range []string{"", "garbage", "0vCPU 1GB", "1vCPU -2GB", "1e30vCPU 1GB"} {
		cpu, memory := parseFargateCapacity(value)
		require.Zero(t, cpu, value)
		require.Zero(t, memory, value)
	}
}

func TestNodeInfoReadsCloudCapacityAndZone(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gke-pool-1", Labels: map[string]string{
			corev1.LabelInstanceTypeStable: "n2-standard-4", corev1.LabelTopologyRegion: "us-central1",
			corev1.LabelTopologyZone: "us-central1-a", "cloud.google.com/gke-spot": "true",
		}},
		Spec:   corev1.NodeSpec{ProviderID: "gce://project/us-central1-a/gke-pool-1"},
		Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux"}},
	}
	info := nodeInfo("prod", node)
	require.Equal(t, "gcp", info.Cloud)
	require.Equal(t, "spot", info.Capacity)
	require.Equal(t, "us-central1-a", info.Zone)
	require.Equal(t, "n2-standard-4", info.InstanceType)
	require.False(t, info.Priced, "prices are set by the data provider")
}
