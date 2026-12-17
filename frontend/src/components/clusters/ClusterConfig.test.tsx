import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { ClusterInfo, ContextInfo, SettingsResponse } from '../../types/cluster';

vi.mock('../../services/api', () => ({
  clusterApi: {
    getSettings: vi.fn(),
    getKubeconfig: vi.fn(),
    getClusters: vi.fn(),
    uploadKubeconfig: vi.fn(),
    addCluster: vi.fn(),
    removeCluster: vi.fn(),
    removeContext: vi.fn(),
  },
}));

import { clusterApi } from '../../services/api';
import { ClusterConfig } from './ClusterConfig';

const api = vi.mocked(clusterApi);

function setup(settings: SettingsResponse | Error, clusters: ClusterInfo[], contexts: ContextInfo[] = []) {
  if (settings instanceof Error) {
    api.getSettings.mockRejectedValue(settings);
  } else {
    api.getSettings.mockResolvedValue(settings);
  }
  api.getKubeconfig.mockResolvedValue({ filename: '', contexts });
  api.getClusters.mockResolvedValue({ clusters });
}

const inCluster: SettingsResponse = { version: '1.0.0', inCluster: true, allowClusterChanges: false };
const local: SettingsResponse = { version: '1.0.0', inCluster: false, allowClusterChanges: true };

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => {});
});

describe('ClusterConfig when cluster changes are off', () => {
  it('lists the connected clusters read-only, sorted by name', async () => {
    setup(inCluster, [
      { name: 'zeta', context: 'zeta', status: 'connected' },
      { name: 'prod', context: 'in-cluster', status: 'connected' },
    ]);
    render(<ClusterConfig />);

    const prod = await screen.findByText('prod');
    const zeta = screen.getByText('zeta');
    expect(prod.compareDocumentPosition(zeta) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    // The context is shown on hover only when it differs from the name
    expect(prod).toHaveAttribute('title', 'in-cluster');
    expect(zeta).not.toHaveAttribute('title');

    expect(screen.queryByRole('button', { name: /browse|add more/i })).not.toBeInTheDocument();
    expect(screen.queryByTitle(/click to (dis)?connect/i)).not.toBeInTheDocument();
    expect(screen.queryByTitle('Remove from list')).not.toBeInTheDocument();
  });

  it('says where clusters come from when none is connected', async () => {
    setup(inCluster, []);
    render(<ClusterConfig />);

    expect(await screen.findByText(/no cluster is connected/i)).toHaveTextContent(/kcogs logs/);
    expect(screen.queryByRole('button', { name: /browse/i })).not.toBeInTheDocument();
  });
});

describe('ClusterConfig when cluster changes are allowed', () => {
  it('offers to browse for kubeconfigs when none is loaded', async () => {
    setup(local, []);
    render(<ClusterConfig />);

    expect(await screen.findByRole('button', { name: 'Browse...' })).toBeEnabled();
    expect(screen.getByText(/select kubeconfig files/i)).toBeInTheDocument();
  });

  it('shows contexts that can be connected, disconnected, and removed', async () => {
    setup(
      local,
      [{ name: 'prod', context: 'prod', status: 'connected' }],
      [
        { name: 'prod', cluster: 'prod', isCurrent: true },
        { name: 'dev', cluster: 'dev', isCurrent: false },
      ],
    );
    render(<ClusterConfig />);

    expect(await screen.findByTitle('Click to disconnect')).toHaveTextContent('prod');
    expect(screen.getByTitle('Click to connect')).toHaveTextContent('dev');
    expect(screen.getAllByTitle('Remove from list')).toHaveLength(2);
    expect(screen.getByRole('button', { name: 'Add More...' })).toBeInTheDocument();
  });

  it('connects a context when clicked', async () => {
    setup(local, [], [{ name: 'dev', cluster: 'dev', isCurrent: false }]);
    api.addCluster.mockResolvedValue();
    const onClusterChange = vi.fn();
    render(<ClusterConfig onClusterChange={onClusterChange} />);

    api.getClusters.mockResolvedValue({ clusters: [{ name: 'dev', context: 'dev', status: 'connected' }] });
    await userEvent.click(await screen.findByTitle('Click to connect'));

    expect(api.addCluster).toHaveBeenCalledWith('dev', 'dev');
    expect(await screen.findByTitle('Click to disconnect')).toHaveTextContent('dev');
    expect(onClusterChange).toHaveBeenCalled();
  });
});

describe('ClusterConfig when the settings request fails', () => {
  it('falls back to the editable view, which the server still guards', async () => {
    setup(new Error('Network Error'), []);
    render(<ClusterConfig />);

    // loadConfig fails as a whole, so nothing is loaded and kubeconfigs can be chosen;
    // the server refuses the upload with 403 if changes are off
    await waitFor(() => expect(console.error).toHaveBeenCalled());
    expect(screen.getByRole('button', { name: 'Browse...' })).toBeInTheDocument();
  });
});

// An axios-style error as the API client rejects with
function apiError(status: number, error: string, details?: string) {
  return Object.assign(new Error(`Request failed with status code ${status}`), {
    response: { status, data: { error, details } },
  });
}

function fileInput(container: HTMLElement): HTMLInputElement {
  const input = container.querySelector<HTMLInputElement>('input[type="file"]');
  if (!input) throw new Error('no file input');
  return input;
}

describe('ClusterConfig uploading kubeconfigs', () => {
  it('uploads the files, connects new contexts, and reports the ones that fail', async () => {
    setup(
      local,
      [{ name: 'prod', context: 'prod', status: 'connected' }],
      [{ name: 'prod', cluster: 'prod', isCurrent: true }],
    );
    vi.spyOn(console, 'warn').mockImplementation(() => {});
    api.uploadKubeconfig.mockResolvedValue({
      filename: 'a, b',
      contexts: [
        { name: 'prod', cluster: 'prod', isCurrent: true },
        { name: 'dev', cluster: 'dev', isCurrent: false },
        { name: 'broken', cluster: 'broken', isCurrent: false },
      ],
    });
    api.addCluster.mockImplementation(async (name) => {
      if (name === 'broken') throw apiError(500, 'Failed to add cluster', 'connection refused');
    });
    const onClusterChange = vi.fn();
    const { container } = render(<ClusterConfig onClusterChange={onClusterChange} />);
    await screen.findByTitle('Click to disconnect');

    api.getClusters.mockResolvedValue({
      clusters: [
        { name: 'prod', context: 'prod', status: 'connected' },
        { name: 'dev', context: 'dev', status: 'connected' },
      ],
    });
    const files = [new File(['a'], 'a.yaml'), new File(['b'], 'b.yaml')];
    await userEvent.upload(fileInput(container), files);

    expect(api.uploadKubeconfig).toHaveBeenCalledWith(files);
    // Only contexts that weren't already connected are connected
    expect(api.addCluster).toHaveBeenCalledTimes(2);
    expect(api.addCluster).not.toHaveBeenCalledWith('prod', 'prod');
    expect(await screen.findByTitle('connection refused')).toHaveTextContent('broken');
    expect(screen.getAllByTitle('Click to disconnect')).toHaveLength(2);
    expect(onClusterChange).toHaveBeenCalledTimes(1);
    expect(fileInput(container).value).toBe('');
  });

  it('shows why an upload was refused', async () => {
    setup(local, []);
    api.uploadKubeconfig.mockRejectedValue(
      apiError(403, 'Cluster changes are turned off', 'set KCOGS_ALLOW_CLUSTER_CHANGES=true'),
    );
    const { container } = render(<ClusterConfig />);
    await screen.findByRole('button', { name: 'Browse...' });

    await userEvent.upload(fileInput(container), new File(['a'], 'a.yaml'));

    expect(
      await screen.findByText('Cluster changes are turned off: set KCOGS_ALLOW_CLUSTER_CHANGES=true'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Browse...' })).toBeEnabled();
  });

  it('opens the file picker from Browse', async () => {
    setup(local, []);
    const { container } = render(<ClusterConfig />);
    const click = vi.spyOn(fileInput(container), 'click');

    await userEvent.click(await screen.findByRole('button', { name: 'Browse...' }));
    expect(click).toHaveBeenCalled();
  });
});

describe('ClusterConfig changing connections', () => {
  const contexts = [{ name: 'prod', cluster: 'prod', isCurrent: true }];
  const connected = [{ name: 'prod', context: 'prod', status: 'connected' }];

  it('disconnects a connected context when clicked', async () => {
    setup(local, connected, contexts);
    api.removeCluster.mockResolvedValue();
    render(<ClusterConfig />);

    api.getClusters.mockResolvedValue({ clusters: [] });
    await userEvent.click(await screen.findByTitle('Click to disconnect'));

    expect(api.removeCluster).toHaveBeenCalledWith('prod');
    expect(await screen.findByTitle('Click to connect')).toHaveTextContent('prod');
  });

  it('shows an error when disconnecting fails', async () => {
    setup(local, connected, contexts);
    api.removeCluster.mockRejectedValue(apiError(403, 'Cluster changes are turned off'));
    render(<ClusterConfig />);

    await userEvent.click(await screen.findByTitle('Click to disconnect'));
    expect(await screen.findByText('Cluster changes are turned off')).toBeInTheDocument();
  });

  it('marks a context that fails to connect, and clears the mark once it connects', async () => {
    setup(local, [], contexts);
    api.addCluster.mockRejectedValueOnce(apiError(500, 'Failed to add cluster', 'no route to host'));
    render(<ClusterConfig />);

    await userEvent.click(await screen.findByTitle('Click to connect'));
    const failed = await screen.findByTitle('no route to host');

    api.addCluster.mockResolvedValue();
    api.getClusters.mockResolvedValue({ clusters: connected });
    await userEvent.click(failed);
    expect(await screen.findByTitle('Click to disconnect')).toHaveTextContent('prod');
  });

  it('removes a context from the list', async () => {
    setup(local, connected, contexts);
    api.removeContext.mockResolvedValue({ filename: '', contexts: [] });
    const onClusterChange = vi.fn();
    render(<ClusterConfig onClusterChange={onClusterChange} />);

    api.getClusters.mockResolvedValue({ clusters: [] });
    await userEvent.click(await screen.findByTitle('Remove from list'));

    expect(api.removeContext).toHaveBeenCalledWith('prod');
    expect(api.removeCluster).not.toHaveBeenCalled();
    expect(await screen.findByRole('button', { name: 'Browse...' })).toBeInTheDocument();
    expect(onClusterChange).toHaveBeenCalled();
  });

  it('shows an error when removing a context fails', async () => {
    setup(local, connected, contexts);
    api.removeContext.mockRejectedValue(apiError(403, 'Cluster changes are turned off'));
    render(<ClusterConfig />);

    await userEvent.click(await screen.findByTitle('Remove from list'));
    expect(await screen.findByText('Cluster changes are turned off')).toBeInTheDocument();
  });
});

describe('ClusterConfig panel', () => {
  it('collapses to a count of connected clusters', async () => {
    setup(inCluster, [{ name: 'prod', context: 'in-cluster', status: 'connected' }]);
    render(<ClusterConfig />);
    await screen.findByText('prod');

    await userEvent.click(screen.getByRole('button', { name: /cluster configuration/i }));
    expect(screen.queryByText('prod')).not.toBeInTheDocument();
    expect(screen.getByText('(1 connected)')).toBeInTheDocument();
  });

  it('refreshes on request, only once a cluster is connected', async () => {
    setup(inCluster, []);
    const onRefresh = vi.fn();
    const { rerender } = render(<ClusterConfig onRefresh={onRefresh} />);
    expect(await screen.findByRole('button', { name: 'Refresh' })).toBeDisabled();

    rerender(<ClusterConfig onRefresh={onRefresh} loading />);
    expect(screen.getByRole('button', { name: 'Refreshing...' })).toBeDisabled();
  });

  it('calls onRefresh when Refresh is clicked', async () => {
    setup(inCluster, [{ name: 'prod', context: 'in-cluster', status: 'connected' }]);
    const onRefresh = vi.fn();
    render(<ClusterConfig onRefresh={onRefresh} />);

    await userEvent.click(await screen.findByRole('button', { name: 'Refresh' }));
    expect(onRefresh).toHaveBeenCalled();
  });
});
