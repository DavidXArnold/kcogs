package cluster

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/pager"
	podresource "k8s.io/component-helpers/resource"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/pricing"
)

// GetNodes returns all nodes in the cluster, with the cloud and capacity
// that decide how each is priced. Prices are set later by the data provider.
func (c *Client) GetNodes(ctx context.Context) ([]cogs.NodeInfo, error) {
	items, err := listAll[corev1.Node](ctx, func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
		return c.clientset.CoreV1().Nodes().List(ctx, opts)
	}, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing nodes: %w", err)
	}

	nodes := make([]cogs.NodeInfo, 0, len(items))
	for i := range items {
		nodes = append(nodes, nodeInfo(c.name, &items[i]))
	}
	return nodes, nil
}

func nodeInfo(clusterName string, node *corev1.Node) cogs.NodeInfo {
	instanceType := node.Labels[corev1.LabelInstanceTypeStable]
	if instanceType == "" {
		instanceType = node.Labels[corev1.LabelInstanceType]
	}
	region := node.Labels[corev1.LabelTopologyRegion]
	if region == "" {
		region = node.Labels[corev1.LabelFailureDomainBetaRegion]
	}
	return cogs.NodeInfo{
		Name:         node.Name,
		ClusterName:  clusterName,
		InstanceType: instanceType,
		Region:       region,
		Zone:         node.Labels[corev1.LabelTopologyZone],
		Cloud:        string(pricing.NodeCloud(node)),
		Capacity:     string(pricing.NodeCapacity(node)),
		CPUCapacity:  node.Status.Capacity.Cpu().MilliValue(),
		MemCapacity:  node.Status.Capacity.Memory().Value(),
		CPUAlloc:     node.Status.Allocatable.Cpu().MilliValue(),
		MemAlloc:     node.Status.Allocatable.Memory().Value(),
		Labels:       node.Labels,
		IsFargate:    pricing.IsFargate(node),
	}
}

// GetPods returns the cluster's running pods in every namespace. Allocation
// needs every tenant of a node, so namespaces are filtered only after costs
// are allocated.
func (c *Client) GetPods(ctx context.Context) ([]cogs.PodInfo, error) {
	opts := metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("status.phase", string(corev1.PodRunning)).String()}
	items, err := listAll[corev1.Pod](ctx, func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
		return c.clientset.CoreV1().Pods(corev1.NamespaceAll).List(ctx, opts)
	}, opts)
	if err != nil {
		return nil, fmt.Errorf("listing pods: %w", err)
	}

	owners := c.workloadOwners(ctx, items)
	pods := make([]cogs.PodInfo, 0, len(items))
	for i := range items {
		pod := &items[i]
		if pod.Status.Phase != corev1.PodRunning || pod.Spec.NodeName == "" {
			continue
		}

		// Requests the way the scheduler counts them: pod-level resources,
		// native sidecars, the init-container peak, and pod overhead
		requests := podresource.PodRequests(pod, podresource.PodResourcesOptions{})
		fargateCPU, fargateMemory := parseFargateCapacity(pod.Annotations[fargateCapacityAnnotation])
		workloadName, workloadKind := owners.workload(pod)

		pods = append(pods, cogs.PodInfo{
			Name:          pod.Name,
			Namespace:     pod.Namespace,
			ClusterName:   c.name,
			NodeName:      pod.Spec.NodeName,
			WorkloadName:  workloadName,
			WorkloadKind:  workloadKind,
			CPURequest:    requests.Cpu().MilliValue(),
			MemoryRequest: requests.Memory().Value(),
			FargateCPU:    fargateCPU,
			FargateMemory: fargateMemory,
			Labels:        pod.Labels,
		})
	}
	return pods, nil
}

// listAll reads every page of a list, so large clusters don't return one
// response holding every object.
func listAll[T any](ctx context.Context, list pager.ListPageFunc, opts metav1.ListOptions) ([]T, error) {
	var items []T
	err := pager.New(list).EachListItem(ctx, opts, func(item runtime.Object) error {
		typed, ok := any(item).(*T)
		if !ok {
			return fmt.Errorf("unexpected list item %T", item)
		}
		items = append(items, *typed)
		return nil
	})
	return items, err
}

// fargateCapacityAnnotation is set by EKS on each Fargate pod and holds the size
// AWS provisioned and bills for it, for example "0.25vCPU 0.5GB".
const fargateCapacityAnnotation = "CapacityProvisioned"

const bytesPerGiB = 1 << 30

// parseFargateCapacity returns the millicores and bytes in a CapacityProvisioned
// value, or zeros if the value is empty, malformed, or out of range.
func parseFargateCapacity(value string) (int64, int64) {
	var vCPU, gb float64
	if _, err := fmt.Sscanf(value, "%fvCPU %fGB", &vCPU, &gb); err != nil {
		return 0, 0
	}
	if !(vCPU > 0 && vCPU < math.MaxInt64/1000 && gb > 0 && gb < math.MaxInt64/bytesPerGiB) {
		return 0, 0
	}
	return int64(vCPU * 1000), int64(gb * bytesPerGiB)
}

// workloadOwners resolves pods to the workloads that own them. A pod's
// controller is often a ReplicaSet or Job whose own controller (a
// Deployment, Argo Rollout, or CronJob) is the workload people know.
type workloadOwners struct {
	// replicaSets and jobs map namespace/name to each object's controller,
	// nil for one without a controller. A nil map means the list failed.
	replicaSets map[string]*metav1.OwnerReference
	jobs        map[string]*metav1.OwnerReference
}

// workloadOwners lists the ReplicaSets and Jobs the pods belong to, but only
// the kinds some pod has as its controller. A list that fails (RBAC, say) is
// logged, and pods fall back to what their own metadata says.
func (c *Client) workloadOwners(ctx context.Context, pods []corev1.Pod) workloadOwners {
	var owners workloadOwners
	if hasController(pods, "apps/v1", "ReplicaSet") {
		owners.replicaSets = c.controllerIndex(ctx, "ReplicaSets", func(ctx context.Context) ([]metav1.Object, error) {
			items, err := listAll[appsv1.ReplicaSet](ctx, func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
				return c.clientset.AppsV1().ReplicaSets(corev1.NamespaceAll).List(ctx, opts)
			}, metav1.ListOptions{})
			return objects(items), err
		})
	}
	if hasController(pods, "batch/v1", "Job") {
		owners.jobs = c.controllerIndex(ctx, "Jobs", func(ctx context.Context) ([]metav1.Object, error) {
			items, err := listAll[batchv1.Job](ctx, func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
				return c.clientset.BatchV1().Jobs(corev1.NamespaceAll).List(ctx, opts)
			}, metav1.ListOptions{})
			return objects(items), err
		})
	}
	return owners
}

func objects[T any, PT interface {
	*T
	metav1.Object
}](items []T) []metav1.Object {
	result := make([]metav1.Object, len(items))
	for i := range items {
		result[i] = PT(&items[i])
	}
	return result
}

func (c *Client) controllerIndex(ctx context.Context, kind string, list func(context.Context) ([]metav1.Object, error)) map[string]*metav1.OwnerReference {
	items, err := list(ctx)
	if err != nil {
		slog.Warn("listing workload owners failed; pods are attributed from their own metadata",
			"cluster", c.name, "kind", kind, "error", err)
		return nil
	}
	index := make(map[string]*metav1.OwnerReference, len(items))
	for _, item := range items {
		index[item.GetNamespace()+"/"+item.GetName()] = metav1.GetControllerOfNoCopy(item)
	}
	return index
}

func hasController(pods []corev1.Pod, apiVersion, kind string) bool {
	for i := range pods {
		if owner := metav1.GetControllerOfNoCopy(&pods[i]); owner != nil && owner.APIVersion == apiVersion && owner.Kind == kind {
			return true
		}
	}
	return false
}

// workload names the workload a pod's cost counts toward: its controller,
// with a ReplicaSet rolled up to its Deployment (or other controller) and a
// Job to its CronJob. A pod without a controller is its own workload.
func (owners workloadOwners) workload(pod *corev1.Pod) (string, string) {
	controller := metav1.GetControllerOfNoCopy(pod)
	if controller == nil {
		return pod.Name, "Pod"
	}
	switch {
	case controller.APIVersion == "apps/v1" && controller.Kind == "ReplicaSet":
		if owners.replicaSets == nil {
			return replicaSetWorkloadFromLabels(pod, controller.Name)
		}
		return rollUp(owners.replicaSets, pod.Namespace, controller)
	case controller.APIVersion == "batch/v1" && controller.Kind == "Job":
		if owners.jobs == nil {
			return controller.Name, controller.Kind
		}
		return rollUp(owners.jobs, pod.Namespace, controller)
	default:
		return controller.Name, controller.Kind
	}
}

// rollUp is the controller's own controller, or the controller itself when
// it has none or was not listed.
func rollUp(index map[string]*metav1.OwnerReference, namespace string, controller *metav1.OwnerReference) (string, string) {
	if owner := index[namespace+"/"+controller.Name]; owner != nil {
		return owner.Name, owner.Kind
	}
	return controller.Name, controller.Kind
}

// replicaSetWorkloadFromLabels attributes a pod to its Deployment when the
// ReplicaSets could not be listed. A Deployment names its ReplicaSets
// <deployment>-<pod-template-hash> and labels their pods with the hash, so
// only a name ending in the pod's own hash is a Deployment's; any other
// ReplicaSet is reported as itself.
func replicaSetWorkloadFromLabels(pod *corev1.Pod, replicaSetName string) (string, string) {
	hash := pod.Labels[appsv1.DefaultDeploymentUniqueLabelKey]
	if deployment, ok := strings.CutSuffix(replicaSetName, "-"+hash); hash != "" && ok && deployment != "" {
		return deployment, "Deployment"
	}
	return replicaSetName, "ReplicaSet"
}
