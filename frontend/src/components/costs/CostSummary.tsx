import type React from 'react';

interface CostSummaryProps {
  selectedCost: number;
  totalCost: number;
  selectedCount: number;
  totalCount: number;
  countLabel: string;
  currency: string;
  unpricedNodes?: number;
}

export const CostSummary: React.FC<CostSummaryProps> = ({
  selectedCost,
  totalCost,
  selectedCount,
  totalCount,
  countLabel,
  currency,
  unpricedNodes = 0,
}) => {
  const formatCost = (cost: number, decimals: number = 2) => {
    return new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: currency,
      minimumFractionDigits: decimals,
      maximumFractionDigits: decimals,
    }).format(cost);
  };

  const selectedDaily = selectedCost * 24;
  const totalDaily = totalCost * 24;
  const selectedMonthly = selectedCost * 730;
  const totalMonthly = totalCost * 730;

  // Client and server add these up in different orders, so allow for float noise
  const showCostTotal = Math.abs(selectedCost - totalCost) > 1e-6;
  const showCountTotal = selectedCount !== totalCount;

  return (
    <div className="mb-6">
      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
        {/* Hourly Cost */}
        <div className="bg-white overflow-hidden shadow rounded-lg">
          <div className="px-4 py-5 sm:p-6">
            <dt className="text-sm font-medium text-gray-500 truncate">Hourly Cost</dt>
            {showCostTotal ? (
              <dd className="mt-1">
                <div className="text-2xl font-semibold text-gray-900">{formatCost(selectedCost)}</div>
                <div className="text-sm text-gray-500">of {formatCost(totalCost)} total</div>
              </dd>
            ) : (
              <dd className="mt-1 text-2xl font-semibold text-gray-900">{formatCost(totalCost)}</dd>
            )}
          </div>
        </div>

        {/* Daily Cost */}
        <div className="bg-white overflow-hidden shadow rounded-lg">
          <div className="px-4 py-5 sm:p-6">
            <dt className="text-sm font-medium text-gray-500 truncate">Daily Cost</dt>
            {showCostTotal ? (
              <dd className="mt-1">
                <div className="text-2xl font-semibold text-gray-900">{formatCost(selectedDaily)}</div>
                <div className="text-sm text-gray-500">of {formatCost(totalDaily)} total</div>
              </dd>
            ) : (
              <dd className="mt-1 text-2xl font-semibold text-gray-900">{formatCost(totalDaily)}</dd>
            )}
          </div>
        </div>

        {/* Monthly Cost */}
        <div className="bg-white overflow-hidden shadow rounded-lg">
          <div className="px-4 py-5 sm:p-6">
            <dt className="text-sm font-medium text-gray-500 truncate">Monthly Cost</dt>
            {showCostTotal ? (
              <dd className="mt-1">
                <div className="text-2xl font-semibold text-gray-900">{formatCost(selectedMonthly)}</div>
                <div className="text-sm text-gray-500">of {formatCost(totalMonthly)} total</div>
              </dd>
            ) : (
              <dd className="mt-1 text-2xl font-semibold text-gray-900">{formatCost(totalMonthly)}</dd>
            )}
          </div>
        </div>

        {/* Resource Count */}
        <div className="bg-white overflow-hidden shadow rounded-lg">
          <div className="px-4 py-5 sm:p-6">
            <dt className="text-sm font-medium text-gray-500 truncate">{countLabel}</dt>
            {showCountTotal ? (
              <dd className="mt-1">
                <div className="text-2xl font-semibold text-gray-900">{selectedCount}</div>
                <div className="text-sm text-gray-500">of {totalCount} total</div>
              </dd>
            ) : (
              <dd className="mt-1 text-2xl font-semibold text-gray-900">{totalCount}</dd>
            )}
          </div>
        </div>
      </div>
      {unpricedNodes > 0 && (
        <p className="mt-2 text-sm text-amber-700">
          Costs leave out {unpricedNodes} node{unpricedNodes === 1 ? '' : 's'} without a price.
        </p>
      )}
    </div>
  );
};
