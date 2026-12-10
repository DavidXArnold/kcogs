import type React from 'react';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useAppDispatch, useAppSelector } from '../../hooks/useAppDispatch';
import { fetchAlgorithms, fetchCosts } from '../../store/costSlice';
import { ClusterConfig } from '../clusters/ClusterConfig';
import { CostSummary } from './CostSummary';
import { CostTable } from './CostTable';
import { PricingIssues } from './PricingIssues';

type TabType = 'clusters' | 'nodes' | 'namespaces' | 'workloads';

const tabs: { id: TabType; label: string }[] = [
  { id: 'clusters', label: 'Clusters' },
  { id: 'nodes', label: 'Nodes' },
  { id: 'namespaces', label: 'Namespaces' },
  { id: 'workloads', label: 'Workloads' },
];

// Idle rows balance a tab against the total, but aren't namespaces or workloads
const countWithoutIdle = (rows: { isIdle?: boolean }[] | undefined) => rows?.filter((row) => !row.isIdle).length || 0;

export const CostDashboard: React.FC = () => {
  const dispatch = useAppDispatch();
  const { data, loading, error, algorithms } = useAppSelector((state) => state.costs);
  const [activeTab, setActiveTab] = useState<TabType>('clusters');
  const [filter, setFilter] = useState('');

  const refreshData = useCallback(() => {
    dispatch(fetchCosts());
  }, [dispatch]);

  useEffect(() => {
    dispatch(fetchAlgorithms());
    dispatch(fetchCosts());

    // Auto-refresh every 5 minutes
    const interval = setInterval(
      () => {
        dispatch(fetchCosts());
      },
      5 * 60 * 1000,
    );

    return () => clearInterval(interval);
  }, [dispatch]);

  // A price list still loading (the first GCP catalog read, say) answers on a
  // later request, so ask again shortly rather than at the next refresh
  const pricingPending = data?.pricingPending ?? false;
  useEffect(() => {
    if (!pricingPending || loading) return;
    const retry = setTimeout(() => dispatch(fetchCosts()), 10 * 1000);
    return () => clearTimeout(retry);
  }, [dispatch, pricingPending, loading]);

  // Filter data based on active tab and filter text
  // Supports negative filters with "!" prefix (e.g., "!fargate" hides matches)
  const filteredData = useMemo(() => {
    if (!data) return null;

    const matchesFilter = (searchableFields: string[]): boolean => {
      if (!filter.trim()) return true;

      const terms = filter
        .toLowerCase()
        .split(/\s+/)
        .filter((t) => t);
      const combined = searchableFields.join(' ').toLowerCase();

      for (const term of terms) {
        if (term.startsWith('!') && term.length > 1) {
          // Negative filter: exclude if matches
          const searchTerm = term.slice(1);
          if (combined.includes(searchTerm)) return false;
        } else {
          // Positive filter: include only if matches
          if (!combined.includes(term)) return false;
        }
      }
      return true;
    };

    return {
      clusters: data.clusters?.filter((c) => matchesFilter([c.name, ...(c.clouds ?? [])])),
      nodes: data.nodes?.filter((n) =>
        matchesFilter([n.name, n.cluster, n.instanceType, n.region, n.zone ?? '', n.cloud ?? '', n.capacity ?? '']),
      ),
      namespaces: data.namespaces?.filter((ns) => matchesFilter([ns.namespace, ns.cluster])),
      workloads: data.workloads?.filter((wl) => matchesFilter([wl.name, wl.namespace, wl.cluster, wl.kind])),
    };
  }, [data, filter]);

  const getTabCount = (tab: TabType): { filtered: number; total: number } => {
    if (!data) return { filtered: 0, total: 0 };
    switch (tab) {
      case 'clusters':
        return {
          filtered: filteredData?.clusters?.length || 0,
          total: data.clusters?.length || 0,
        };
      case 'nodes':
        return {
          filtered: filteredData?.nodes?.length || 0,
          total: data.nodes?.length || 0,
        };
      case 'namespaces':
        return {
          filtered: countWithoutIdle(filteredData?.namespaces),
          total: countWithoutIdle(data.namespaces),
        };
      case 'workloads':
        return {
          filtered: countWithoutIdle(filteredData?.workloads),
          total: countWithoutIdle(data.workloads),
        };
    }
  };

  const formatTabCount = (tab: TabType): string => {
    const { filtered, total } = getTabCount(tab);
    if (filtered === total) return String(total);
    return `${filtered}/${total}`;
  };

  // Each tab is a complete breakdown of the same spend, so only the active
  // tab's rows are added up. Adding tabs together would multiply the cost.
  const selectedCost = useMemo(() => {
    if (!filteredData) return 0;
    const items: { totalCost?: number; hourlyCost?: number | null }[] | undefined = filteredData[activeTab];
    return items?.reduce((sum, item) => sum + (item.totalCost ?? item.hourlyCost ?? 0), 0) || 0;
  }, [filteredData, activeTab]);

  const activeTabCount = getTabCount(activeTab);
  const activeTabLabel = tabs.find((tab) => tab.id === activeTab)?.label ?? '';

  const exportToCSV = () => {
    if (!filteredData) return;

    let headers: string[] = [];
    let rows: string[][] = [];

    const dailyCost = (hourly: number) => hourly * 24;
    const monthlyCost = (hourly: number) => hourly * 730;
    // An unpriced node's cost is unknown, so its cells are left empty, not 0
    const costCells = (hourly: number | null) =>
      hourly === null
        ? ['', '', '']
        : [hourly.toFixed(4), dailyCost(hourly).toFixed(2), monthlyCost(hourly).toFixed(2)];

    switch (activeTab) {
      case 'clusters':
        headers = [
          'Cluster',
          'Cloud',
          'Nodes',
          'Unpriced Nodes',
          'Pods',
          'Namespaces',
          'Hourly Cost',
          'Daily Cost',
          'Monthly Cost',
        ];
        rows = (filteredData.clusters || []).map((c) => [
          c.name,
          (c.clouds ?? []).join(' '),
          String(c.nodeCount),
          String(c.unpricedNodeCount),
          String(c.podCount),
          String(c.namespaceCount),
          ...costCells(c.totalCost),
        ]);
        break;
      case 'nodes':
        headers = [
          'Cluster',
          'Node',
          'Type',
          'Capacity',
          'Cloud',
          'Region',
          'Zone',
          'CPU',
          'Memory',
          'Pods',
          'Hourly Cost',
          'Daily Cost',
          'Monthly Cost',
          'Pricing Issue',
        ];
        rows = (filteredData.nodes || []).map((n) => [
          n.cluster,
          n.name,
          n.instanceType,
          n.capacity ?? '',
          n.cloud ?? '',
          n.region,
          n.zone ?? '',
          n.cpuCapacity,
          n.memCapacity,
          String(n.podCount),
          ...costCells(n.hourlyCost),
          n.pricingIssue ?? '',
        ]);
        break;
      case 'namespaces':
        headers = ['Cluster', 'Namespace', 'Pods', 'Hourly Cost', 'Daily Cost', 'Monthly Cost'];
        rows = (filteredData.namespaces || []).map((ns) => [
          ns.cluster,
          ns.namespace,
          String(ns.podCount),
          ...costCells(ns.totalCost),
        ]);
        break;
      case 'workloads':
        headers = ['Cluster', 'Namespace', 'Workload', 'Kind', 'Pods', 'Hourly Cost', 'Daily Cost', 'Monthly Cost'];
        rows = (filteredData.workloads || []).map((wl) => [
          wl.cluster,
          wl.namespace,
          wl.name,
          wl.kind,
          String(wl.podCount),
          ...costCells(wl.totalCost),
        ]);
        break;
    }

    const escapeCSV = (value: string) => {
      if (value.includes(',') || value.includes('"') || value.includes('\n')) {
        return `"${value.replace(/"/g, '""')}"`;
      }
      return value;
    };

    const csvContent = [headers.map(escapeCSV).join(','), ...rows.map((row) => row.map(escapeCSV).join(','))].join(
      '\n',
    );

    const blob = new Blob([csvContent], { type: 'text/csv;charset=utf-8;' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.setAttribute('href', url);
    link.setAttribute('download', `kcogs-${activeTab}-${new Date().toISOString().split('T')[0]}.csv`);
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
    URL.revokeObjectURL(url);
  };

  return (
    <div>
      {/* Cluster Configuration */}
      <ClusterConfig
        onClusterChange={refreshData}
        onRefresh={refreshData}
        loading={loading}
        showAlgorithm={algorithms.length > 0}
      />

      {/* Error Display */}
      {error && (
        <div className="bg-red-50 border border-red-200 rounded-md p-4 mb-6">
          <div className="flex">
            <div className="flex-shrink-0">
              <svg className="h-5 w-5 text-red-400" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fillRule="evenodd"
                  d="M10 18a8 8 0 100-16 8 8 0 000 16zM8.707 7.293a1 1 0 00-1.414 1.414L8.586 10l-1.293 1.293a1 1 0 101.414 1.414L10 11.414l1.293 1.293a1 1 0 001.414-1.414L11.414 10l1.293-1.293a1 1 0 00-1.414-1.414L10 8.586 8.707 7.293z"
                  clipRule="evenodd"
                />
              </svg>
            </div>
            <div className="ml-3">
              <h3 className="text-sm font-medium text-red-800">Error loading costs</h3>
              <p className="mt-1 text-sm text-red-700">{error}</p>
            </div>
          </div>
        </div>
      )}

      {/* Loading State */}
      {loading && !data && (
        <div className="flex items-center justify-center h-64">
          <div className="animate-spin rounded-full h-12 w-12 border-b-2 border-blue-600"></div>
        </div>
      )}

      {/* Cost Data */}
      {data && data.clusters && data.clusters.length > 0 && (
        <>
          <PricingIssues issues={data.pricingIssues} />

          <CostSummary
            selectedCost={selectedCost}
            totalCost={data.totalCost}
            selectedCount={activeTabCount.filtered}
            totalCount={activeTabCount.total}
            countLabel={activeTabLabel}
            currency={data.currency}
            unpricedNodes={data.unpricedNodes}
          />

          {/* Tabs and Filter */}
          <div className="bg-white shadow rounded-lg">
            <div className="border-b border-gray-200">
              <div className="flex items-center justify-between px-4">
                {/* Tab Buttons */}
                <nav className="flex -mb-px">
                  {tabs.map((tab) => (
                    <button
                      key={tab.id}
                      onClick={() => setActiveTab(tab.id)}
                      className={`py-4 px-6 text-sm font-medium border-b-2 ${
                        activeTab === tab.id
                          ? 'border-blue-500 text-blue-600'
                          : 'border-transparent text-gray-500 hover:text-gray-700 hover:border-gray-300'
                      }`}
                    >
                      {tab.label}
                      <span
                        className={`ml-2 py-0.5 px-2 rounded-full text-xs ${
                          activeTab === tab.id ? 'bg-blue-100 text-blue-600' : 'bg-gray-100 text-gray-500'
                        }`}
                      >
                        {formatTabCount(tab.id)}
                      </span>
                    </button>
                  ))}
                </nav>

                {/* Filter Input and Export */}
                <div className="py-3 flex items-center gap-3">
                  <div className="relative">
                    <div className="absolute inset-y-0 left-0 pl-3 flex items-center pointer-events-none">
                      <svg className="h-4 w-4 text-gray-400" fill="none" viewBox="0 0 24 24" stroke="currentColor">
                        <path
                          strokeLinecap="round"
                          strokeLinejoin="round"
                          strokeWidth={2}
                          d="M21 21l-6-6m2-5a7 7 0 11-14 0 7 7 0 0114 0z"
                        />
                      </svg>
                    </div>
                    <input
                      type="text"
                      placeholder="Filter..."
                      value={filter}
                      onChange={(e) => setFilter(e.target.value)}
                      className="block w-64 pl-9 pr-3 py-2 border border-gray-300 rounded-md text-sm placeholder-gray-400 focus:outline-none focus:ring-1 focus:ring-blue-500 focus:border-blue-500"
                    />
                    {filter && (
                      <button
                        onClick={() => setFilter('')}
                        className="absolute inset-y-0 right-0 pr-3 flex items-center"
                      >
                        <svg
                          className="h-4 w-4 text-gray-400 hover:text-gray-600"
                          fill="none"
                          viewBox="0 0 24 24"
                          stroke="currentColor"
                        >
                          <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
                        </svg>
                      </button>
                    )}
                  </div>
                  <button
                    onClick={exportToCSV}
                    className="px-3 py-2 text-sm bg-green-600 text-white rounded-md hover:bg-green-700 flex items-center gap-1"
                  >
                    <svg className="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor">
                      <path
                        strokeLinecap="round"
                        strokeLinejoin="round"
                        strokeWidth={2}
                        d="M12 10v6m0 0l-3-3m3 3l3-3m2 8H7a2 2 0 01-2-2V5a2 2 0 012-2h5.586a1 1 0 01.707.293l5.414 5.414a1 1 0 01.293.707V19a2 2 0 01-2 2z"
                      />
                    </svg>
                    Export CSV
                  </button>
                </div>
              </div>
            </div>

            {/* Tab Content */}
            <div>
              {activeTab === 'clusters' && <CostTable clusters={filteredData?.clusters} />}
              {activeTab === 'nodes' && <CostTable nodes={filteredData?.nodes} />}
              {activeTab === 'namespaces' && <CostTable namespaces={filteredData?.namespaces} />}
              {activeTab === 'workloads' && <CostTable workloads={filteredData?.workloads} />}
            </div>
          </div>
        </>
      )}

      {/* No Data Message */}
      {(!data || !data.clusters || data.clusters.length === 0) && !loading && (
        <div className="bg-blue-50 border border-blue-200 rounded-md p-4">
          <p className="text-sm text-blue-700">
            No cost data available. Connect to a cluster using the configuration above to see cost data.
          </p>
        </div>
      )}
    </div>
  );
};
