import { beforeEach, describe, expect, it, vi } from 'vitest';

// The axios instance api.ts creates, replaced so no request leaves the test
const http = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  delete: vi.fn(),
}));

vi.mock('axios', () => ({
  default: { create: () => http },
}));

import { clusterApi, costApi } from './api';

beforeEach(() => {
  http.get.mockReset();
  http.post.mockReset();
  http.delete.mockReset();
});

describe('clusterApi.getSettings', () => {
  it('reads GET /config', async () => {
    const settings = { version: '1.2.3', inCluster: true, allowClusterChanges: false };
    http.get.mockResolvedValue({ data: settings });

    await expect(clusterApi.getSettings()).resolves.toEqual(settings);
    expect(http.get).toHaveBeenCalledWith('/config');
  });

  it('passes a failed request on to the caller', async () => {
    http.get.mockRejectedValue(new Error('Network Error'));
    await expect(clusterApi.getSettings()).rejects.toThrow('Network Error');
  });
});

describe('clusterApi cluster changes', () => {
  it('uploads every kubeconfig file in one form', async () => {
    http.post.mockResolvedValue({ data: { filename: 'a, b', contexts: [] } });
    const files = [new File(['a'], 'a'), new File(['b'], 'b')];

    await clusterApi.uploadKubeconfig(files);

    const [url, form] = http.post.mock.calls[0];
    expect(url).toBe('/kubeconfig');
    expect((form as FormData).getAll('kubeconfig')).toHaveLength(2);
  });

  it('adds, removes, and lists clusters', async () => {
    http.get.mockResolvedValue({ data: { clusters: [] } });
    http.post.mockResolvedValue({ data: {} });
    http.delete.mockResolvedValue({ data: { filename: '', contexts: [] } });

    await clusterApi.addCluster('prod', 'prod-ctx');
    await clusterApi.removeCluster('prod');
    await clusterApi.removeContext('prod-ctx');
    await clusterApi.getClusters();
    await clusterApi.getKubeconfig();

    expect(http.post).toHaveBeenCalledWith('/clusters', { name: 'prod', context: 'prod-ctx' });
    expect(http.delete).toHaveBeenCalledWith('/clusters/prod');
    expect(http.delete).toHaveBeenCalledWith('/contexts/prod-ctx');
    expect(http.get).toHaveBeenCalledWith('/clusters');
    expect(http.get).toHaveBeenCalledWith('/kubeconfig');
  });
});

describe('costApi', () => {
  it('sends filters as comma-separated query parameters', async () => {
    http.get.mockResolvedValue({ data: {} });

    await costApi.getCosts({ clusters: ['a', 'b'], namespaces: ['ns'], algorithm: 'capacity-based' });
    await costApi.getClusterCosts({ clusters: ['a'], namespaces: ['ignored'] });
    await costApi.getNamespaceCosts({});
    await costApi.getAlgorithms();
    await costApi.getClusterCosts({ algorithm: 'request-based' });
    await costApi.getNamespaceCosts({ clusters: ['a'], namespaces: ['x', 'y'], algorithm: 'request-based' });

    expect(http.get).toHaveBeenNthCalledWith(1, '/costs?cluster=a%2Cb&namespace=ns&algorithm=capacity-based');
    expect(http.get).toHaveBeenNthCalledWith(2, '/costs/clusters?cluster=a');
    expect(http.get).toHaveBeenNthCalledWith(3, '/costs/namespaces?');
    expect(http.get).toHaveBeenNthCalledWith(4, '/algorithms');
    expect(http.get).toHaveBeenNthCalledWith(5, '/costs/clusters?algorithm=request-based');
    expect(http.get).toHaveBeenNthCalledWith(6, '/costs/namespaces?cluster=a&namespace=x%2Cy&algorithm=request-based');
  });
});
