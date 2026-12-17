package costapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/johnjeffers/infra-utilities/kcogs/backend/internal/apis/cost/v1alpha1"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

var observedAt = time.Date(2026, 12, 15, 15, 20, 0, 0, time.UTC)

// fakeSource serves a fixed calculation for cluster "prod", with nodes and
// pods of another cluster mixed in to check they're left out.
type fakeSource struct {
	err   error
	empty bool
}

func (f fakeSource) Costs(context.Context) (store.Snapshot, *cogs.CalculationResult, error) {
	if f.err != nil {
		return store.Snapshot{}, nil, f.err
	}
	result := &cogs.CalculationResult{AlgorithmID: cogs.AlgorithmRequestBased, Timestamp: observedAt, ClusterCosts: map[string]*cogs.ClusterCost{}}
	if f.empty {
		return store.Snapshot{}, result, nil
	}
	snapshot := store.Snapshot{
		Nodes: []cogs.NodeInfo{
			{Name: "node-a", ClusterName: "prod", InstanceType: "m5.large", Region: "us-east-1", Zone: "us-east-1a", Cloud: "aws", Capacity: "on-demand", HourlyCost: 1, Priced: true},
			{Name: "node-b", ClusterName: "prod", InstanceType: "Standard_D4s_v5", PricingIssue: "unsupported"},
			{Name: "fargate-ip-10-0-0-1", ClusterName: "prod", Region: "us-east-1", Cloud: "aws", Capacity: "fargate", HourlyCost: 0.05, Priced: true, IsFargate: true},
			{Name: "node-x", ClusterName: "other", HourlyCost: 9, Priced: true},
		},
		Pods: []cogs.PodInfo{
			{Name: "checkout-1", ClusterName: "prod", NodeName: "node-a"},
			{Name: "checkout-2", ClusterName: "prod", NodeName: "node-a"},
			{Name: "checkout", ClusterName: "prod", NodeName: "node-a"},
			{Name: "proxy-x", ClusterName: "prod", NodeName: "node-b"},
			{Name: "job", ClusterName: "prod", NodeName: "fargate-ip-10-0-0-1"},
			{Name: "elsewhere", ClusterName: "other", NodeName: "node-a"},
		},
	}
	result.ClusterCosts["prod"] = &cogs.ClusterCost{
		ClusterName: "prod", TotalCost: 1.05, IdleCost: 0.25, NodeCount: 3, UnpricedNodeCount: 1, PodCount: 5,
		NamespaceCosts: map[string]*cogs.NamespaceCost{
			"payments": {Namespace: "payments", TotalCost: 0.6, WorkloadCosts: map[string]*cogs.WorkloadCost{
				"Deployment/checkout": {Name: "checkout", Kind: "Deployment", TotalCost: 0.4, Pods: []*cogs.PodCost{{}, {}}},
				"Pod/checkout":        {Name: "checkout", Kind: "Pod", TotalCost: 0.2, Pods: []*cogs.PodCost{{}}},
			}},
			"batch": {Namespace: "batch", TotalCost: 0.05, WorkloadCosts: map[string]*cogs.WorkloadCost{
				"CronJob/report":                 {Name: "report", Kind: "CronJob", TotalCost: 0.05, Pods: []*cogs.PodCost{{}}},
				"AutoscalingListener/runner-set": {Name: "runner-set", Kind: "AutoscalingListener"},
			}},
		},
	}
	result.ClusterCosts["other"] = &cogs.ClusterCost{ClusterName: "other", TotalCost: 9, NamespaceCosts: map[string]*cogs.NamespaceCost{}}
	return snapshot, result, nil
}

const tableAccept = "application/json;as=Table;v=v1;g=meta.k8s.io,application/json;as=Table;v=v1beta1;g=meta.k8s.io,application/json"

func get(t *testing.T, h http.Handler, path string, accept ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if len(accept) > 0 {
		req.Header.Set("Accept", accept[0])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v), rec.Body.String())
	return v
}

func requireStatus(t *testing.T, rec *httptest.ResponseRecorder, code int, reason metav1.StatusReason) metav1.Status {
	t.Helper()
	require.Equal(t, code, rec.Code, rec.Body.String())
	status := decode[metav1.Status](t, rec)
	require.Equal(t, "Status", status.Kind)
	require.Equal(t, metav1.StatusFailure, status.Status)
	require.Equal(t, reason, status.Reason)
	require.EqualValues(t, code, status.Code)
	return status
}

func handler() http.Handler {
	return NewHandler(fakeSource{}, "prod")
}

const base = "/apis/cost.kcogs.io/v1alpha1"

func TestDiscovery(t *testing.T) {
	h := handler()

	groups := decode[metav1.APIGroupList](t, get(t, h, "/apis"))
	require.Equal(t, "APIGroupList", groups.Kind)
	require.Len(t, groups.Groups, 1)
	require.Equal(t, "cost.kcogs.io", groups.Groups[0].Name)

	group := decode[metav1.APIGroup](t, get(t, h, "/apis/cost.kcogs.io/"))
	require.Equal(t, "cost.kcogs.io/v1alpha1", group.PreferredVersion.GroupVersion)

	resources := decode[metav1.APIResourceList](t, get(t, h, base))
	require.Equal(t, "cost.kcogs.io/v1alpha1", resources.GroupVersion)
	byName := map[string]metav1.APIResource{}
	for _, r := range resources.APIResources {
		byName[r.Name] = r
		require.Equal(t, metav1.Verbs{"get", "list"}, r.Verbs, r.Name)
		require.Equal(t, []string{"kcogs"}, r.Categories, r.Name)
	}
	require.Equal(t, map[string]bool{"clustercosts": false, "namespacecosts": true, "workloadcosts": true, "nodecosts": false},
		map[string]bool{
			"clustercosts": byName["clustercosts"].Namespaced, "namespacecosts": byName["namespacecosts"].Namespaced,
			"workloadcosts": byName["workloadcosts"].Namespaced, "nodecosts": byName["nodecosts"].Namespaced,
		})
	require.Equal(t, "WorkloadCost", byName["workloadcosts"].Kind)
	require.Equal(t, "workloadcost", byName["workloadcosts"].SingularName)
}

func TestClusterCost(t *testing.T) {
	h := handler()
	list := decode[costv1alpha1.ClusterCostList](t, get(t, h, base+"/clustercosts"))
	require.Equal(t, "ClusterCostList", list.Kind)
	require.Equal(t, "cost.kcogs.io/v1alpha1", list.APIVersion)
	require.Len(t, list.Items, 1, "only the cluster kcogs runs in")

	rec := get(t, h, base+"/clustercosts/prod")
	require.Contains(t, rec.Body.String(), `"observedAt":"2026-12-15T15:20:00Z"`)
	cc := decode[costv1alpha1.ClusterCost](t, rec)
	cc.Status.ObservedAt = metav1.NewTime(cc.Status.ObservedAt.UTC())
	require.Equal(t, "ClusterCost", cc.Kind)
	require.Equal(t, "prod", cc.Name)
	require.Equal(t, costv1alpha1.ClusterCostStatus{
		CostStatus: costv1alpha1.CostStatus{
			HourlyCost: "1.0500", MonthlyCost: "766.50", Currency: "USD", Algorithm: "request-based",
			PricedBy: "list", ObservedAt: metav1.NewTime(observedAt),
		},
		IdleHourlyCost: "0.2500", Nodes: 3, UnpricedNodes: 1, Pods: 5, Namespaces: 2,
	}, cc.Status)
}

func TestEmptyCluster(t *testing.T) {
	h := NewHandler(fakeSource{empty: true}, "prod")
	cc := decode[costv1alpha1.ClusterCost](t, get(t, h, base+"/clustercosts/prod"))
	require.Equal(t, "0.0000", cc.Status.HourlyCost)
	require.Zero(t, cc.Status.Nodes)
	require.Empty(t, decode[costv1alpha1.NamespaceCostList](t, get(t, h, base+"/namespacecosts")).Items)
}

func TestNamespaceCosts(t *testing.T) {
	h := handler()
	all := decode[costv1alpha1.NamespaceCostList](t, get(t, h, base+"/namespacecosts"))
	require.Equal(t, "NamespaceCostList", all.Kind)
	require.Equal(t, []string{"batch", "payments"}, []string{all.Items[0].Name, all.Items[1].Name}, "sorted")

	one := decode[costv1alpha1.NamespaceCostList](t, get(t, h, base+"/namespaces/payments/namespacecosts"))
	require.Len(t, one.Items, 1)
	payments := one.Items[0]
	require.Equal(t, "payments", payments.Namespace, "lives in the namespace it describes")
	require.Equal(t, "0.6000", payments.Status.HourlyCost)
	require.Equal(t, "438.00", payments.Status.MonthlyCost)
	require.Equal(t, 3, payments.Status.Pods)
	require.Equal(t, 2, payments.Status.Workloads)

	got := decode[costv1alpha1.NamespaceCost](t, get(t, h, base+"/namespaces/payments/namespacecosts/payments"))
	require.Equal(t, payments, got)

	requireStatus(t, get(t, h, base+"/namespaces/payments/namespacecosts/batch"), http.StatusNotFound, metav1.StatusReasonNotFound)
	require.Empty(t, decode[costv1alpha1.NamespaceCostList](t, get(t, h, base+"/namespaces/empty/namespacecosts")).Items)
}

func TestWorkloadCosts(t *testing.T) {
	h := handler()
	list := decode[costv1alpha1.WorkloadCostList](t, get(t, h, base+"/workloadcosts"))
	names := []string{}
	for _, w := range list.Items {
		names = append(names, w.Namespace+"/"+w.Name)
	}
	// Internal kinds are left out, and names two kinds share get the kind
	require.Equal(t, []string{"batch/report", "payments/checkout.deployment", "payments/checkout.pod"}, names)

	dep := decode[costv1alpha1.WorkloadCost](t, get(t, h, base+"/namespaces/payments/workloadcosts/checkout.deployment"))
	require.Equal(t, costv1alpha1.WorkloadCostSpec{Kind: "Deployment", Name: "checkout"}, dep.Spec)
	require.Equal(t, "0.4000", dep.Status.HourlyCost)
	require.Equal(t, 2, dep.Status.Pods)

	report := decode[costv1alpha1.WorkloadCost](t, get(t, h, base+"/namespaces/batch/workloadcosts/report"))
	require.Equal(t, "CronJob", report.Spec.Kind)
}

func TestNodeCosts(t *testing.T) {
	h := handler()
	list := decode[costv1alpha1.NodeCostList](t, get(t, h, base+"/nodecosts"))
	require.Len(t, list.Items, 3, "only this cluster's nodes")

	a := decode[costv1alpha1.NodeCost](t, get(t, h, base+"/nodecosts/node-a"))
	require.Equal(t, costv1alpha1.NodeCostSpec{InstanceType: "m5.large", Region: "us-east-1", Zone: "us-east-1a", Cloud: "aws", Capacity: "on-demand"}, a.Spec)
	require.Equal(t, "1.0000", a.Status.HourlyCost)
	require.True(t, a.Status.Priced)
	require.Equal(t, 3, a.Status.Pods, "pods of other clusters on a same-named node don't count")

	b := decode[costv1alpha1.NodeCost](t, get(t, h, base+"/nodecosts/node-b"))
	require.False(t, b.Status.Priced)
	require.Empty(t, b.Status.HourlyCost, "an unknown price is not zero")
	require.Empty(t, b.Status.MonthlyCost)
	require.Equal(t, "unsupported", b.Status.PricingIssue)

	f := decode[costv1alpha1.NodeCost](t, get(t, h, base+"/nodecosts/fargate-ip-10-0-0-1"))
	require.Equal(t, "Fargate", f.Spec.InstanceType)
}

func TestTables(t *testing.T) {
	h := handler()
	cases := []struct {
		path    string
		columns []string
		rows    [][]any
	}{
		{base + "/clustercosts", []string{"Name", "Hourly", "Monthly", "Idle", "Nodes", "Unpriced", "Pods", "Algorithm"},
			[][]any{{"prod", "1.0500", "766.50", "0.2500", 3.0, 1.0, 5.0, "request-based"}}},
		{base + "/namespaces/payments/namespacecosts", []string{"Name", "Hourly", "Monthly", "Pods", "Workloads"},
			[][]any{{"payments", "0.6000", "438.00", 3.0, 2.0}}},
		{base + "/namespaces/batch/workloadcosts", []string{"Name", "Kind", "Hourly", "Monthly", "Pods"},
			[][]any{{"report", "CronJob", "0.0500", "36.50", 1.0}}},
		{base + "/nodecosts?fieldSelector=metadata.name%3Dnode-b", []string{"Name", "Instance-Type", "Capacity", "Hourly", "Monthly", "Pods", "Zone", "Issue"},
			[][]any{{"node-b", "Standard_D4s_v5", "", "-", "-", 1.0, "", "unsupported"}}},
	}
	for _, c := range cases {
		table := decode[metav1.Table](t, get(t, h, c.path, tableAccept))
		require.Equal(t, "Table", table.Kind, c.path)
		names := []string{}
		for _, col := range table.ColumnDefinitions {
			names = append(names, col.Name)
		}
		require.Equal(t, c.columns, names, c.path)
		require.Equal(t, "name", table.ColumnDefinitions[0].Format, "kubectl finds the name column by its format")
		rows := [][]any{}
		for _, r := range table.Rows {
			rows = append(rows, r.Cells)
		}
		require.Equal(t, c.rows, rows, c.path)
	}
}

func TestTableRowObjects(t *testing.T) {
	h := handler()
	path := base + "/namespaces/payments/workloadcosts/checkout.pod"

	// By default each row carries the object's metadata, which kubectl uses
	// for the NAMESPACE column of -A
	table := decode[metav1.Table](t, get(t, h, path, tableAccept))
	var meta metav1.PartialObjectMetadata
	require.NoError(t, json.Unmarshal(table.Rows[0].Object.Raw, &meta))
	require.Equal(t, "PartialObjectMetadata", meta.Kind)
	require.Equal(t, "payments", meta.Namespace)
	require.Equal(t, "checkout.pod", meta.Name)

	table = decode[metav1.Table](t, get(t, h, path+"?includeObject=Object", tableAccept))
	var full costv1alpha1.WorkloadCost
	require.NoError(t, json.Unmarshal(table.Rows[0].Object.Raw, &full))
	require.Equal(t, "Pod", full.Spec.Kind)

	table = decode[metav1.Table](t, get(t, h, path+"?includeObject=None", tableAccept))
	require.Empty(t, table.Rows[0].Object.Raw)

	requireStatus(t, get(t, h, path+"?includeObject=Everything", tableAccept), http.StatusBadRequest, metav1.StatusReasonBadRequest)
}

func TestWantsTable(t *testing.T) {
	assert.True(t, wantsTable(tableAccept))
	assert.True(t, wantsTable("application/json; as=Table; g=meta.k8s.io; v=v1"))
	assert.False(t, wantsTable("application/json;as=Table;v=v1beta1;g=meta.k8s.io"), "only v1 tables")
	assert.False(t, wantsTable("application/json"))
	assert.False(t, wantsTable("application/yaml;as=Table;v=v1;g=meta.k8s.io"))
	assert.False(t, wantsTable(";;;"))
	assert.False(t, wantsTable(""))
}

func TestSelectors(t *testing.T) {
	h := handler()
	names := func(path string) []string {
		list := decode[costv1alpha1.WorkloadCostList](t, get(t, h, path))
		out := []string{}
		for _, w := range list.Items {
			out = append(out, w.Name)
		}
		return out
	}
	require.Equal(t, []string{"checkout.pod"}, names(base+"/workloadcosts?fieldSelector=metadata.name%3Dcheckout.pod"))
	require.Equal(t, []string{"report"}, names(base+"/workloadcosts?fieldSelector=metadata.namespace%3Dbatch"))
	require.Len(t, names(base+"/workloadcosts?fieldSelector=metadata.namespace!%3Dbatch"), 2)
	// Cost objects have no labels
	require.Empty(t, names(base+"/workloadcosts?labelSelector=team%3Dpayments"))
	require.Len(t, names(base+"/workloadcosts?labelSelector=!team"), 3)

	requireStatus(t, get(t, h, base+"/workloadcosts?fieldSelector=spec.kind%3DPod"), http.StatusBadRequest, metav1.StatusReasonBadRequest)
	requireStatus(t, get(t, h, base+"/workloadcosts?fieldSelector=%3D%3D%3D"), http.StatusBadRequest, metav1.StatusReasonBadRequest)
	requireStatus(t, get(t, h, base+"/workloadcosts?labelSelector=a%20in%20("), http.StatusBadRequest, metav1.StatusReasonBadRequest)
}

func TestReadOnly(t *testing.T) {
	h := handler()
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, base+"/clustercosts/prod", nil))
		status := requireStatus(t, rec, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed)
		require.Contains(t, status.Message, "read-only")
	}
	status := requireStatus(t, get(t, h, base+"/workloadcosts?watch=true"), http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed)
	require.Contains(t, status.Message, "watch is not supported")
	requireStatus(t, get(t, h, base+"/workloadcosts?watch=1"), http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed)
	requireStatus(t, get(t, h, base+"/watch/workloadcosts"), http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed)
}

func TestNotFound(t *testing.T) {
	h := handler()
	for _, path := range []string{
		"/openapi/v2",
		"/apis/other.group/v1",
		base + "/pods",
		base + "/namespaces/payments",
		base + "/namespaces/payments/clustercosts",
		base + "/namespaces/payments/nodecosts/node-a",
		base + "/workloadcosts/checkout.pod",
		base + "/namespaces/payments/workloadcosts/checkout.pod/status",
		base + "/clustercosts/prod/extra",
	} {
		requireStatus(t, get(t, h, path), http.StatusNotFound, metav1.StatusReasonNotFound)
	}

	status := requireStatus(t, get(t, h, base+"/clustercosts/staging"), http.StatusNotFound, metav1.StatusReasonNotFound)
	require.Equal(t, `clustercosts.cost.kcogs.io "staging" not found`, status.Message, "worded as kubectl expects")
	require.Equal(t, &metav1.StatusDetails{Name: "staging", Group: "cost.kcogs.io", Kind: "clustercosts"}, status.Details)
}

func TestSourceErrors(t *testing.T) {
	h := NewHandler(fakeSource{err: errors.New("listing pods: forbidden")}, "prod")
	status := requireStatus(t, get(t, h, base+"/clustercosts"), http.StatusInternalServerError, metav1.StatusReasonInternalError)
	require.Contains(t, status.Message, "listing pods: forbidden")
	// Discovery doesn't need costs
	require.Equal(t, http.StatusOK, get(t, h, base).Code)
}
