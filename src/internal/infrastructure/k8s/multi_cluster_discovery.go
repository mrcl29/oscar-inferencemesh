package k8s

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

// defaultMultiClusterConcurrency caps simultaneous per-cluster discovery requests.
const defaultMultiClusterConcurrency = 8

// ClusterAdapterEntry binds a cluster ID to an isolated single-cluster discovery adapter.
type ClusterAdapterEntry struct {
	ClusterID string
	Adapter   domain.EndpointDiscoveryPort
}

// MultiClusterDiscoveryAdapter aggregates ready endpoints and lifecycle observations across
// explicitly configured Kubernetes clusters with bounded concurrency and partial-failure isolation.
type MultiClusterDiscoveryAdapter struct {
	clusters       []ClusterAdapterEntry
	maxConcurrency int
}

// NewMultiClusterDiscoveryAdapter creates a MultiClusterDiscoveryAdapter reusing an isolated
// EndpointDiscoveryAdapter per configured cluster.
func NewMultiClusterDiscoveryAdapter(
	baseSettings config.Settings,
	clusters []config.FederatedClusterConfig,
) *MultiClusterDiscoveryAdapter {
	entries := make([]ClusterAdapterEntry, 0, len(clusters))
	for _, cfg := range clusters {
		entries = append(entries, ClusterAdapterEntry{
			ClusterID: cfg.ClusterID,
			Adapter:   NewClusterEndpointDiscoveryAdapter(baseSettings, cfg),
		})
	}
	return NewMultiClusterDiscoveryAdapterWithAdapters(entries, defaultMultiClusterConcurrency)
}

// NewMultiClusterDiscoveryAdapterWithAdapters constructs a MultiClusterDiscoveryAdapter from
// explicit per-cluster adapter entries.
func NewMultiClusterDiscoveryAdapterWithAdapters(
	entries []ClusterAdapterEntry,
	maxConcurrency int,
) *MultiClusterDiscoveryAdapter {
	if maxConcurrency <= 0 {
		maxConcurrency = defaultMultiClusterConcurrency
	}
	copied := make([]ClusterAdapterEntry, len(entries))
	copy(copied, entries)
	return &MultiClusterDiscoveryAdapter{
		clusters:       copied,
		maxConcurrency: maxConcurrency,
	}
}

// DiscoverFederated queries all configured clusters concurrently with bounded parallelism,
// returning ready endpoints from healthy clusters alongside per-cluster failure statuses.
func (m *MultiClusterDiscoveryAdapter) DiscoverFederated(
	ctx context.Context,
	modelName string,
) (domain.FederatedDiscoveryResult, error) {
	if len(m.clusters) == 0 {
		return domain.FederatedDiscoveryResult{}, fmt.Errorf("no federated clusters configured")
	}
	if err := ctx.Err(); err != nil {
		return domain.FederatedDiscoveryResult{}, err
	}

	type clusterOutcome struct {
		status    domain.ClusterDiscoveryStatus
		endpoints []domain.WorkerEndpoint
	}

	outcomes := make([]clusterOutcome, len(m.clusters))
	sem := make(chan struct{}, m.maxConcurrency)
	var wg sync.WaitGroup

	for i, entry := range m.clusters {
		wg.Add(1)
		go func(idx int, e ClusterAdapterEntry) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = clusterOutcome{
					status: domain.ClusterDiscoveryStatus{
						ClusterID: e.ClusterID,
						Healthy:   false,
						Error:     ctx.Err().Error(),
					},
				}
				return
			}

			eps, err := e.Adapter.ListEndpoints(ctx, modelName)
			if err != nil {
				outcomes[idx] = clusterOutcome{
					status: domain.ClusterDiscoveryStatus{
						ClusterID: e.ClusterID,
						Healthy:   false,
						Error:     err.Error(),
					},
				}
				return
			}

			ready := make([]domain.WorkerEndpoint, 0, len(eps))
			for _, ep := range eps {
				if !ep.Ready {
					continue
				}
				if ep.ClusterID == "" {
					ep.ClusterID = e.ClusterID
				}
				ready = append(ready, ep)
			}

			outcomes[idx] = clusterOutcome{
				status: domain.ClusterDiscoveryStatus{
					ClusterID:     e.ClusterID,
					Healthy:       true,
					EndpointCount: len(ready),
				},
				endpoints: ready,
			}
		}(i, entry)
	}

	wg.Wait()

	var result domain.FederatedDiscoveryResult
	result.Clusters = make([]domain.ClusterDiscoveryStatus, 0, len(outcomes))
	for _, out := range outcomes {
		result.Clusters = append(result.Clusters, out.status)
		if out.status.Healthy {
			result.Endpoints = append(result.Endpoints, out.endpoints...)
		}
	}

	sort.Slice(result.Clusters, func(i, j int) bool {
		return result.Clusters[i].ClusterID < result.Clusters[j].ClusterID
	})
	sort.Slice(result.Endpoints, func(i, j int) bool {
		ki, kj := result.Endpoints[i].Key(), result.Endpoints[j].Key()
		if ki != kj {
			return ki < kj
		}
		return result.Endpoints[i].SocketAddress() < result.Endpoints[j].SocketAddress()
	})

	// Partial-failure tolerance: healthy clusters still contribute endpoints as long as
	// at least one cluster succeeded. Only return an error when AllFailed() is true.
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if result.AllFailed() {
		return result, fmt.Errorf("all %d cluster(s) failed discovery: %s", len(result.Clusters), result.FailedClusterSummary())
	}
	return result, nil
}

// ListEndpoints implements domain.EndpointDiscoveryPort by delegating to DiscoverFederated.
func (m *MultiClusterDiscoveryAdapter) ListEndpoints(
	ctx context.Context,
	modelName string,
) ([]domain.WorkerEndpoint, error) {
	res, err := m.DiscoverFederated(ctx, modelName)
	if err != nil {
		return nil, err
	}
	return res.Endpoints, nil
}

// ObserveLifecycle aggregates worker lifecycle states across all configured clusters.
func (m *MultiClusterDiscoveryAdapter) ObserveLifecycle(
	ctx context.Context,
	modelName string,
) (domain.WorkerLifecycleSnapshot, error) {
	now := time.Now().UTC()
	if len(m.clusters) == 0 {
		return domain.WorkerLifecycleSnapshot{
			State:      domain.WorkerLifecycleAbsent,
			ObservedAt: now,
			Error:      "no federated clusters configured",
		}, fmt.Errorf("no federated clusters configured")
	}
	if err := ctx.Err(); err != nil {
		return domain.WorkerLifecycleSnapshot{
			State:      domain.WorkerLifecycleAbsent,
			ObservedAt: now,
			Error:      err.Error(),
		}, err
	}

	type lcOutcome struct {
		clusterID string
		snap      domain.WorkerLifecycleSnapshot
		err       error
	}

	outcomes := make([]lcOutcome, len(m.clusters))
	sem := make(chan struct{}, m.maxConcurrency)
	var wg sync.WaitGroup

	for i, entry := range m.clusters {
		wg.Add(1)
		go func(idx int, e ClusterAdapterEntry) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = lcOutcome{clusterID: e.ClusterID, err: ctx.Err()}
				return
			}

			if obs, ok := e.Adapter.(domain.WorkerLifecycleObserverPort); ok {
				snap, err := obs.ObserveLifecycle(ctx, modelName)
				outcomes[idx] = lcOutcome{clusterID: e.ClusterID, snap: snap, err: err}
				return
			}
			// Fallback for adapters that do not implement WorkerLifecycleObserverPort:
			// derive a coarse ready/absent snapshot from ListEndpoints.
			eps, err := e.Adapter.ListEndpoints(ctx, modelName)
			if err != nil {
				outcomes[idx] = lcOutcome{clusterID: e.ClusterID, err: err}
				return
			}
			readyCount := 0
			for _, ep := range eps {
				if ep.Ready {
					readyCount++
				}
			}
			state := domain.WorkerLifecycleAbsent
			if readyCount > 0 {
				state = domain.WorkerLifecycleReady
			}
			outcomes[idx] = lcOutcome{
				clusterID: e.ClusterID,
				snap: domain.WorkerLifecycleSnapshot{
					State:      state,
					ReadyCount: readyCount,
					TotalCount: readyCount,
					ObservedAt: now,
				},
			}
		}(i, entry)
	}

	wg.Wait()

	agg := domain.WorkerLifecycleSnapshot{
		State:      domain.WorkerLifecycleAbsent,
		ObservedAt: time.Now().UTC(),
	}
	var errParts []string
	healthyClusters := 0
	for _, out := range outcomes {
		if out.err != nil {
			errParts = append(errParts, out.clusterID+": "+out.err.Error())
			continue
		}
		healthyClusters++
		agg.ReadyCount += out.snap.ReadyCount
		agg.ProvisioningCount += out.snap.ProvisioningCount
		agg.ModelLoadingCount += out.snap.ModelLoadingCount
		agg.FailedCount += out.snap.FailedCount
		agg.TotalCount += out.snap.TotalCount
	}

	switch {
	case agg.ReadyCount > 0:
		agg.State = domain.WorkerLifecycleReady
	case agg.ModelLoadingCount > 0:
		agg.State = domain.WorkerLifecycleModelLoading
	case agg.ProvisioningCount > 0:
		agg.State = domain.WorkerLifecycleProvisioning
	case agg.FailedCount > 0:
		agg.State = domain.WorkerLifecycleFailed
	default:
		agg.State = domain.WorkerLifecycleAbsent
	}

	if len(errParts) > 0 {
		sort.Strings(errParts)
		agg.Error = strings.Join(errParts, "; ")
	}
	if err := ctx.Err(); err != nil {
		return agg, err
	}
	if healthyClusters == 0 {
		return agg, fmt.Errorf("all %d cluster(s) failed lifecycle observation: %s", len(m.clusters), agg.Error)
	}
	return agg, nil
}

// VerifyEndpointReachability concurrently probes TCP reachability to every endpoint's
// SocketAddress, returning a map keyed by ep.Key() where nil indicates a successful dial.
func VerifyEndpointReachability(
	ctx context.Context,
	endpoints []domain.WorkerEndpoint,
	timeout time.Duration,
) map[string]error {
	results := make(map[string]error, len(endpoints))
	if len(endpoints) == 0 {
		return results
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	dialer := net.Dialer{Timeout: timeout}

	for _, ep := range endpoints {
		wg.Add(1)
		go func(target domain.WorkerEndpoint) {
			defer wg.Done()
			conn, err := dialer.DialContext(ctx, "tcp", target.SocketAddress())
			if err == nil {
				_ = conn.Close()
			}
			mu.Lock()
			results[target.Key()] = err
			mu.Unlock()
		}(ep)
	}

	wg.Wait()
	return results
}
