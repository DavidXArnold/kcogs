import type React from 'react';
import type { PricingIssueSummary } from '../../types/cost';
import { cloudLabels, issueHint } from './pricingLabels';

interface PricingIssuesProps {
  issues?: PricingIssueSummary[];
}

// Lists the nodes without a price and what to do about each group. Their
// cost is unknown, so it is in no total.
export const PricingIssues: React.FC<PricingIssuesProps> = ({ issues }) => {
  if (!issues?.length) return null;
  const onlyPending = issues.every((issue) => issue.issue === 'pending');
  const tone = onlyPending ? 'bg-blue-50 border-blue-200 text-blue-800' : 'bg-amber-50 border-amber-200 text-amber-800';

  return (
    <div className={`border rounded-md p-4 mb-6 ${tone}`}>
      <h3 className="text-sm font-medium">
        {onlyPending ? 'Loading prices' : 'Some nodes have no price and are left out of every total'}
      </h3>
      <ul className="mt-2 space-y-1 text-sm">
        {issues.map((issue) => {
          const cloud = issue.cloud ? `${cloudLabels[issue.cloud]} ` : '';
          const nodes = `${issue.nodeCount} ${cloud}node${issue.nodeCount === 1 ? '' : 's'}`;
          return (
            <li key={`${issue.cluster}-${issue.cloud ?? ''}-${issue.issue}`}>
              <span className="font-medium">{issue.cluster}</span>: {nodes}. {issueHint(issue.issue, issue.cloud)}
            </li>
          );
        })}
      </ul>
    </div>
  );
};
