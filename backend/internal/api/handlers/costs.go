package handlers

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/pricing"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

// CostsHandler handles cost-related requests
type CostsHandler struct {
	calculator *cogs.Calculator
	provider   store.DataProvider
}

// NewCostsHandler creates a new costs handler
func NewCostsHandler(calculator *cogs.Calculator, provider store.DataProvider) *CostsHandler {
	return &CostsHandler{
		calculator: calculator,
		provider:   provider,
	}
}

// costQuery is a cost request's filters and algorithm.
type costQuery struct {
	clusters    []string
	namespaces  []string
	algorithmID cogs.AlgorithmID
}

func parseCostQuery(r *http.Request) costQuery {
	query := r.URL.Query()
	return costQuery{
		clusters:    parseCSV(query.Get("cluster")),
		namespaces:  parseCSV(query.Get("namespace")),
		algorithmID: cogs.AlgorithmID(query.Get("algorithm")),
	}
}

// costs reads the selected clusters and allocates their costs. Pods in every
// namespace take part, since each node's cost is shared by all its tenants;
// the namespace filter only selects which rows the response shows.
func (h *CostsHandler) costs(w http.ResponseWriter, r *http.Request) (costQuery, store.Snapshot, *cogs.CalculationResult, bool) {
	q := parseCostQuery(r)
	snapshot, err := h.provider.Snapshot(r.Context(), q.clusters)
	if err != nil {
		h.sendError(w, http.StatusInternalServerError, "Failed to read clusters", err.Error())
		return q, snapshot, nil, false
	}
	result, err := h.calculator.Calculate(r.Context(), q.algorithmID, snapshot.Nodes, snapshot.Pods, cogs.AlgorithmParams{})
	if err != nil {
		h.sendError(w, http.StatusBadRequest, "Failed to calculate costs", err.Error())
		return q, snapshot, nil, false
	}
	return q, snapshot, result, true
}

// GetCosts handles GET /api/v1/costs
func (h *CostsHandler) GetCosts(w http.ResponseWriter, r *http.Request) {
	q, snapshot, result, ok := h.costs(w, r)
	if !ok {
		return
	}
	resp := newCostResponse(result, snapshot, q)
	resp.Clusters = clusterDTOs(result, snapshot.Nodes)
	resp.Namespaces = namespaceDTOs(result, q.namespaces)
	resp.Workloads = workloadDTOs(result, q.namespaces)
	resp.Nodes = nodeDTOs(snapshot)
	writeJSON(w, resp)
}

// GetClusterCosts handles GET /api/v1/costs/clusters
func (h *CostsHandler) GetClusterCosts(w http.ResponseWriter, r *http.Request) {
	q, snapshot, result, ok := h.costs(w, r)
	if !ok {
		return
	}
	q.namespaces = nil
	resp := newCostResponse(result, snapshot, q)
	resp.Clusters = clusterDTOs(result, snapshot.Nodes)
	writeJSON(w, resp)
}

// GetNamespaceCosts handles GET /api/v1/costs/namespaces
func (h *CostsHandler) GetNamespaceCosts(w http.ResponseWriter, r *http.Request) {
	q, snapshot, result, ok := h.costs(w, r)
	if !ok {
		return
	}
	resp := newCostResponse(result, snapshot, q)
	resp.Namespaces = namespaceDTOs(result, q.namespaces)
	writeJSON(w, resp)
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}

// newCostResponse holds what every cost response carries: the total and
// which nodes have no price, and why.
func newCostResponse(result *cogs.CalculationResult, snapshot store.Snapshot, q costQuery) CostResponse {
	resp := CostResponse{
		Timestamp: result.Timestamp,
		Algorithm: AlgorithmMeta{ID: string(result.AlgorithmID)},
		TotalCost: float64(result.TotalCost),
		Currency:  "USD",
		Filters:   AppliedFilters{Clusters: q.clusters, Namespaces: q.namespaces},
	}
	type issueKey struct{ cluster, cloud, issue string }
	counts := make(map[issueKey]int)
	for _, node := range snapshot.Nodes {
		if node.Priced {
			continue
		}
		resp.UnpricedNodes++
		counts[issueKey{node.ClusterName, node.Cloud, node.PricingIssue}]++
		if node.PricingIssue == string(pricing.IssuePending) {
			resp.PricingPending = true
		}
	}
	for key, count := range counts {
		resp.PricingIssues = append(resp.PricingIssues, PricingIssueDTO{
			Cluster: key.cluster, Cloud: key.cloud, Issue: key.issue, NodeCount: count,
		})
	}
	slices.SortFunc(resp.PricingIssues, func(a, b PricingIssueDTO) int {
		return cmp.Or(cmp.Compare(a.Cluster, b.Cluster), cmp.Compare(a.Cloud, b.Cloud), cmp.Compare(a.Issue, b.Issue))
	})
	return resp
}

func clusterDTOs(result *cogs.CalculationResult, nodes []cogs.NodeInfo) []ClusterCostDTO {
	regions := make(map[string]map[string]bool)
	clouds := make(map[string]map[string]bool)
	for _, node := range nodes {
		addTo(regions, node.ClusterName, node.Region)
		addTo(clouds, node.ClusterName, node.Cloud)
	}
	dtos := make([]ClusterCostDTO, 0, len(result.ClusterCosts))
	for _, cc := range result.ClusterCosts {
		dtos = append(dtos, ClusterCostDTO{
			Name:              cc.ClusterName,
			Region:            strings.Join(slices.Sorted(maps.Keys(regions[cc.ClusterName])), ", "),
			Clouds:            slices.Sorted(maps.Keys(clouds[cc.ClusterName])),
			TotalCost:         float64(cc.TotalCost),
			IdleCost:          float64(cc.IdleCost),
			NodeCount:         cc.NodeCount,
			UnpricedNodeCount: cc.UnpricedNodeCount,
			PodCount:          cc.PodCount,
			NamespaceCount:    len(cc.NamespaceCosts),
		})
	}
	return dtos
}

func addTo(sets map[string]map[string]bool, key, value string) {
	if value == "" {
		return
	}
	if sets[key] == nil {
		sets[key] = make(map[string]bool)
	}
	sets[key][value] = true
}

// inNamespaces reports whether a namespace passes the filter.
func inNamespaces(namespace string, namespaces []string) bool {
	return len(namespaces) == 0 || slices.Contains(namespaces, namespace)
}

func namespaceDTOs(result *cogs.CalculationResult, namespaces []string) []NamespaceCostDTO {
	var dtos []NamespaceCostDTO
	for clusterName, cc := range result.ClusterCosts {
		for nsName, nc := range cc.NamespaceCosts {
			if !inNamespaces(nsName, namespaces) {
				continue
			}
			podCount := 0
			for _, wc := range nc.WorkloadCosts {
				podCount += len(wc.Pods)
			}
			dtos = append(dtos, NamespaceCostDTO{
				Cluster:   clusterName,
				Namespace: nsName,
				TotalCost: float64(nc.TotalCost),
				PodCount:  podCount,
			})
		}
		if showIdle(cc, namespaces) {
			dtos = append(dtos, idleNamespaceDTO(cc))
		}
	}
	return dtos
}

func workloadDTOs(result *cogs.CalculationResult, namespaces []string) []WorkloadCostDTO {
	var dtos []WorkloadCostDTO
	for _, cc := range result.ClusterCosts {
		for nsName, nc := range cc.NamespaceCosts {
			if !inNamespaces(nsName, namespaces) {
				continue
			}
			for _, wc := range nc.WorkloadCosts {
				// Skip internal workload types
				if wc.Kind == "AutoscalingListener" {
					continue
				}
				dtos = append(dtos, WorkloadCostDTO{
					Cluster:   cc.ClusterName,
					Namespace: nsName,
					Name:      wc.Name,
					Kind:      wc.Kind,
					TotalCost: float64(wc.TotalCost),
					PodCount:  len(wc.Pods),
				})
			}
		}
		if showIdle(cc, namespaces) {
			dtos = append(dtos, WorkloadCostDTO{
				Cluster:   cc.ClusterName,
				Namespace: idleName,
				Name:      idleName,
				Kind:      "Idle",
				TotalCost: float64(cc.IdleCost),
				IsIdle:    true,
			})
		}
	}
	return dtos
}

func nodeDTOs(snapshot store.Snapshot) []NodeCostDTO {
	podCountByNode := make(map[string]int)
	for _, pod := range snapshot.Pods {
		podCountByNode[pod.ClusterName+"/"+pod.NodeName]++
	}
	dtos := make([]NodeCostDTO, 0, len(snapshot.Nodes))
	for _, node := range snapshot.Nodes {
		instanceType := node.InstanceType
		if node.IsFargate {
			instanceType = "Fargate"
		}
		var hourlyCost *float64
		if node.Priced {
			cost := float64(node.HourlyCost)
			hourlyCost = &cost
		}
		dtos = append(dtos, NodeCostDTO{
			Cluster:        node.ClusterName,
			Name:           node.Name,
			InstanceType:   instanceType,
			Region:         node.Region,
			Zone:           node.Zone,
			Cloud:          node.Cloud,
			Capacity:       node.Capacity,
			HourlyCost:     hourlyCost,
			PricingIssue:   node.PricingIssue,
			PodCount:       podCountByNode[node.ClusterName+"/"+node.Name],
			CPUCapacity:    formatCPU(node.CPUCapacity),
			MemCapacity:    formatMemory(node.MemCapacity),
			CPUCapacityRaw: node.CPUCapacity,
			MemCapacityRaw: node.MemCapacity,
		})
	}
	return dtos
}

// idleName labels the rows holding node cost no pod is charged for. Parentheses
// aren't valid in Kubernetes names, so it can't collide with a real one.
const idleName = "(idle)"

// showIdle reports whether a cluster's idle cost belongs in a response. With a
// namespace filter, pods in other namespaces would be mistaken for idle capacity.
func showIdle(cc *cogs.ClusterCost, namespaces []string) bool {
	return cc.IdleCost > 0 && len(namespaces) == 0
}

func idleNamespaceDTO(cc *cogs.ClusterCost) NamespaceCostDTO {
	return NamespaceCostDTO{
		Cluster:   cc.ClusterName,
		Namespace: idleName,
		TotalCost: float64(cc.IdleCost),
		IsIdle:    true,
	}
}

// formatCPU formats CPU millicores to a human-readable string
func formatCPU(millicores int64) string {
	if millicores >= 1000 {
		return strconv.FormatFloat(float64(millicores)/1000, 'f', -1, 64)
	}
	return fmt.Sprintf("%dm", millicores)
}

// formatScaled renders value/unit to one decimal place, dropping a trailing ".0"
func formatScaled(value, unit int64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(value)/float64(unit)), ".0")
}

// formatMemory formats bytes to a human-readable string
func formatMemory(bytes int64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
	)
	switch {
	case bytes >= GB:
		return formatScaled(bytes, GB) + "Gi"
	case bytes >= MB:
		return formatScaled(bytes, MB) + "Mi"
	case bytes >= KB:
		return formatScaled(bytes, KB) + "Ki"
	default:
		return fmt.Sprintf("%d", bytes)
	}
}

func (h *CostsHandler) sendError(w http.ResponseWriter, code int, message, details string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(ErrorResponse{
		Error:   message,
		Code:    code,
		Details: details,
	})
}

func parseCSV(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}
