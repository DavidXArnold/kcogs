package costapi

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	costv1alpha1 "github.com/johnjeffers/infra-utilities/kcogs/backend/internal/apis/cost/v1alpha1"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

// Source computes the costs the API serves.
type Source interface {
	// Costs reads the cluster and splits its node costs among its pods with
	// the default algorithm.
	Costs(ctx context.Context) (store.Snapshot, *cogs.CalculationResult, error)
}

// item is one object of a resource, with what a Table row shows for it.
type item struct {
	name, namespace string
	object          any
	cells           []any
}

// resource is one of the API's resources.
type resource struct {
	name, singular, kind string
	namespaced           bool
	columns              []metav1.TableColumnDefinition
	items                func(costs) []item
}

func column(name, typ, description string, priority int32) metav1.TableColumnDefinition {
	format := ""
	if name == "Name" {
		format = "name"
	}
	return metav1.TableColumnDefinition{Name: name, Type: typ, Format: format, Description: description, Priority: priority}
}

var (
	nameColumn    = column("Name", "string", "Name of the object", 0)
	hourlyColumn  = column("Hourly", "string", "USD per hour", 0)
	monthlyColumn = column("Monthly", "string", "USD per month (730 hours)", 0)
	podsColumn    = column("Pods", "integer", "Running pods", 0)
)

// resources are served in this order in discovery.
var resources = []resource{
	{
		name: "clustercosts", singular: "clustercost", kind: "ClusterCost",
		columns: []metav1.TableColumnDefinition{
			nameColumn, hourlyColumn, monthlyColumn,
			column("Idle", "string", "USD per hour no pod is charged for", 0),
			column("Nodes", "integer", "Nodes", 0),
			column("Unpriced", "integer", "Nodes without a price, left out of every cost", 0),
			podsColumn,
			column("Algorithm", "string", "How node costs are split among pods", 1),
		},
		items: func(c costs) []item {
			s := c.cluster.Status
			return []item{{c.cluster.Name, "", c.cluster, []any{c.cluster.Name, s.HourlyCost, s.MonthlyCost, s.IdleHourlyCost, s.Nodes, s.UnpricedNodes, s.Pods, s.Algorithm}}}
		},
	},
	{
		name: "namespacecosts", singular: "namespacecost", kind: "NamespaceCost", namespaced: true,
		columns: []metav1.TableColumnDefinition{
			nameColumn, hourlyColumn, monthlyColumn, podsColumn,
			column("Workloads", "integer", "Workloads", 1),
		},
		items: func(c costs) []item {
			out := make([]item, 0, len(c.namespaces))
			for _, o := range c.namespaces {
				s := o.Status
				out = append(out, item{o.Name, o.Namespace, o, []any{o.Name, s.HourlyCost, s.MonthlyCost, s.Pods, s.Workloads}})
			}
			return out
		},
	},
	{
		name: "workloadcosts", singular: "workloadcost", kind: "WorkloadCost", namespaced: true,
		columns: []metav1.TableColumnDefinition{
			nameColumn,
			column("Kind", "string", "Kind of the workload", 0),
			hourlyColumn, monthlyColumn, podsColumn,
		},
		items: func(c costs) []item {
			out := make([]item, 0, len(c.workloads))
			for _, o := range c.workloads {
				s := o.Status
				out = append(out, item{o.Name, o.Namespace, o, []any{o.Name, o.Spec.Kind, s.HourlyCost, s.MonthlyCost, s.Pods}})
			}
			return out
		},
	},
	{
		name: "nodecosts", singular: "nodecost", kind: "NodeCost",
		columns: []metav1.TableColumnDefinition{
			nameColumn,
			column("Instance-Type", "string", "Instance type", 0),
			column("Capacity", "string", "on-demand, spot, or fargate", 0),
			hourlyColumn, monthlyColumn, podsColumn,
			column("Zone", "string", "Availability zone", 1),
			column("Issue", "string", "Why the node has no price", 1),
		},
		items: func(c costs) []item {
			out := make([]item, 0, len(c.nodes))
			for _, o := range c.nodes {
				s := o.Status
				hourlyCell, monthlyCell := s.HourlyCost, s.MonthlyCost
				if !s.Priced {
					hourlyCell, monthlyCell = "-", "-"
				}
				out = append(out, item{o.Name, "", o, []any{o.Name, o.Spec.InstanceType, o.Spec.Capacity, hourlyCell, monthlyCell, s.Pods, o.Spec.Zone, s.PricingIssue}})
			}
			return out
		},
	},
}

func findResource(name string) (resource, bool) {
	for _, r := range resources {
		if r.name == name {
			return r, true
		}
	}
	return resource{}, false
}

// Handler serves cost.kcogs.io/v1alpha1 for one cluster. It does no
// authentication or authorization of its own: Secure adds those.
type Handler struct {
	source      Source
	clusterName string
}

// NewHandler creates a handler for the named cluster.
func NewHandler(source Source, clusterName string) *Handler {
	return &Handler{source: source, clusterName: clusterName}
}

const (
	groupPath   = "/apis/" + costv1alpha1.GroupName
	versionPath = groupPath + "/" + costv1alpha1.Version
)

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed,
			fmt.Sprintf("%s is not supported: cost.kcogs.io is read-only", r.Method), nil)
		return
	}
	switch path := strings.TrimSuffix(r.URL.Path, "/"); path {
	case "/apis":
		writeJSON(w, apiGroupList())
	case groupPath:
		writeJSON(w, apiGroup())
	case versionPath:
		writeJSON(w, apiResourceList())
	default:
		rest, ok := strings.CutPrefix(path, versionPath+"/")
		if !ok {
			writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("the path %q is not served here", r.URL.Path), nil)
			return
		}
		h.serveResource(w, r, strings.Split(rest, "/"))
	}
}

// serveResource answers .../<resource>[/<name>] and
// .../namespaces/<namespace>/<resource>[/<name>].
func (h *Handler) serveResource(w http.ResponseWriter, r *http.Request, segments []string) {
	if segments[0] == "watch" || r.URL.Query().Get("watch") == "true" || r.URL.Query().Get("watch") == "1" {
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed,
			"watch is not supported: costs are computed on request", nil)
		return
	}
	namespace := ""
	if segments[0] == "namespaces" && len(segments) >= 3 {
		namespace, segments = segments[1], segments[2:]
	}
	if len(segments) > 2 {
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("the path %q is not served here", r.URL.Path), nil)
		return
	}
	res, ok := findResource(segments[0])
	if !ok || (namespace != "" && !res.namespaced) || (len(segments) == 2 && res.namespaced && namespace == "") {
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("the server could not find the requested resource (%s)", r.URL.Path), nil)
		return
	}

	selector, err := parseSelectors(r)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error(), nil)
		return
	}

	snapshot, result, err := h.source.Costs(r.Context())
	if err != nil {
		writeStatus(w, http.StatusInternalServerError, metav1.StatusReasonInternalError, "computing costs: "+err.Error(), nil)
		return
	}
	all := res.items(buildCosts(h.clusterName, snapshot, result))

	if len(segments) == 2 {
		name := segments[1]
		for _, it := range all {
			if it.name == name && it.namespace == namespace {
				h.writeObjects(w, r, res, []item{it}, false)
				return
			}
		}
		writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound,
			fmt.Sprintf("%s.%s %q not found", res.name, costv1alpha1.GroupName, name),
			&metav1.StatusDetails{Name: name, Group: costv1alpha1.GroupName, Kind: res.name})
		return
	}

	var matched []item
	for _, it := range all {
		if (namespace == "" || it.namespace == namespace) && selector.matches(it) {
			matched = append(matched, it)
		}
	}
	h.writeObjects(w, r, res, matched, true)
}

// selectors are a list request's label and field selectors.
type selectors struct {
	labels labels.Selector
	fields fields.Selector
}

// selectableFields are the fields a fieldSelector may name.
var selectableFields = map[string]bool{"metadata.name": true, "metadata.namespace": true}

func parseSelectors(r *http.Request) (selectors, error) {
	q := r.URL.Query()
	ls, err := labels.Parse(q.Get("labelSelector"))
	if err != nil {
		return selectors{}, fmt.Errorf("invalid labelSelector: %w", err)
	}
	fs, err := fields.ParseSelector(q.Get("fieldSelector"))
	if err != nil {
		return selectors{}, fmt.Errorf("invalid fieldSelector: %w", err)
	}
	for _, req := range fs.Requirements() {
		if !selectableFields[req.Field] {
			return selectors{}, fmt.Errorf("field label not supported: %s", req.Field)
		}
	}
	return selectors{labels: ls, fields: fs}, nil
}

// matches reports whether an object passes the selectors. Cost objects have
// no labels, so a label selector matches them only if it matches no labels.
func (s selectors) matches(it item) bool {
	return s.labels.Matches(labels.Set{}) &&
		s.fields.Matches(fields.Set{"metadata.name": it.name, "metadata.namespace": it.namespace})
}

// writeObjects writes one object or a list, as JSON or as the Table kubectl
// asks for.
func (h *Handler) writeObjects(w http.ResponseWriter, r *http.Request, res resource, items []item, list bool) {
	if wantsTable(r.Header.Get("Accept")) {
		table, err := buildTable(res, items, r.URL.Query().Get("includeObject"))
		if err != nil {
			writeStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, err.Error(), nil)
			return
		}
		writeJSON(w, table)
		return
	}
	if !list {
		writeJSON(w, items[0].object)
		return
	}
	objects := make([]any, 0, len(items))
	for _, it := range items {
		objects = append(objects, it.object)
	}
	writeJSON(w, struct {
		metav1.TypeMeta `json:",inline"`
		metav1.ListMeta `json:"metadata"`
		Items           []any `json:"items"`
	}{TypeMeta: typeMeta(res.kind + "List"), Items: objects})
}

// wantsTable reports whether the Accept header asks for a meta.k8s.io/v1
// Table, as kubectl get does.
func wantsTable(accept string) bool {
	for _, part := range strings.Split(accept, ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil || mediaType != "application/json" {
			continue
		}
		if params["as"] == "Table" && params["g"] == "meta.k8s.io" && params["v"] == "v1" {
			return true
		}
	}
	return false
}

func buildTable(res resource, items []item, includeObject string) (*metav1.Table, error) {
	table := &metav1.Table{
		TypeMeta:          metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "Table"},
		ColumnDefinitions: res.columns,
		Rows:              make([]metav1.TableRow, 0, len(items)),
	}
	for _, it := range items {
		row := metav1.TableRow{Cells: it.cells}
		var object any
		switch metav1.IncludeObjectPolicy(includeObject) {
		case metav1.IncludeNone:
		case metav1.IncludeObject:
			object = it.object
		case metav1.IncludeMetadata, "":
			object = metav1.PartialObjectMetadata{
				TypeMeta:   metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "PartialObjectMetadata"},
				ObjectMeta: metav1.ObjectMeta{Name: it.name, Namespace: it.namespace},
			}
		default:
			return nil, fmt.Errorf("includeObject must be None, Metadata, or Object, not %q", includeObject)
		}
		if object != nil {
			raw, err := json.Marshal(object)
			if err != nil {
				return nil, err
			}
			row.Object = runtime.RawExtension{Raw: raw}
		}
		table.Rows = append(table.Rows, row)
	}
	return table, nil
}

func apiGroup() metav1.APIGroup {
	version := metav1.GroupVersionForDiscovery{GroupVersion: costv1alpha1.GroupVersion, Version: costv1alpha1.Version}
	return metav1.APIGroup{
		TypeMeta:         metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroup"},
		Name:             costv1alpha1.GroupName,
		Versions:         []metav1.GroupVersionForDiscovery{version},
		PreferredVersion: version,
	}
}

func apiGroupList() metav1.APIGroupList {
	return metav1.APIGroupList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"},
		Groups:   []metav1.APIGroup{apiGroup()},
	}
}

func apiResourceList() metav1.APIResourceList {
	list := metav1.APIResourceList{
		TypeMeta:     metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"},
		GroupVersion: costv1alpha1.GroupVersion,
	}
	for _, res := range resources {
		list.APIResources = append(list.APIResources, metav1.APIResource{
			Name:         res.name,
			SingularName: res.singular,
			Namespaced:   res.namespaced,
			Kind:         res.kind,
			Verbs:        metav1.Verbs{"get", "list"},
			Categories:   []string{"kcogs"},
		})
	}
	return list
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}

// writeStatus writes a Kubernetes Status error, which kubectl shows as is.
func writeStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, message string, details *metav1.StatusDetails) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(metav1.Status{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status:   metav1.StatusFailure,
		Message:  message,
		Reason:   reason,
		Details:  details,
		Code:     int32(code),
	})
}
