package k8s

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

func writeServerCAToFile(t *testing.T, srv *httptest.Server, name string) string {
	t.Helper()
	cert := srv.Certificate()
	if cert == nil {
		t.Fatalf("expected TLS certificate for %s", name)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	path := filepath.Join(t.TempDir(), name+"-ca.crt")
	if err := os.WriteFile(path, caPEM, 0600); err != nil {
		t.Fatalf("write CA file: %v", err)
	}
	return path
}

func fakePodListJSON(pods ...string) []byte {
	return []byte(fmt.Sprintf(`{"items":[%s]}`, strings.Join(pods, ",")))
}

func readyWorkerPodJSON(name, ip string) string {
	return fmt.Sprintf(
		`{"metadata":{"name":%q,"labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Running","podIP":%q,"conditions":[{"type":"Ready","status":"True"}]}}`,
		name, ip,
	)
}

func unreadyWorkerPodJSON(name, ip string) string {
	return fmt.Sprintf(
		`{"metadata":{"name":%q,"labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Running","podIP":%q,"conditions":[{"type":"Ready","status":"False"}]}}`,
		name, ip,
	)
}

func pendingWorkerPodJSON(name string) string {
	return fmt.Sprintf(
		`{"metadata":{"name":%q,"labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Pending"}}`,
		name,
	)
}

func routerPodJSON(name, ip string) string {
	return fmt.Sprintf(
		`{"metadata":{"name":%q,"labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"router-scheduler"}},"status":{"phase":"Running","podIP":%q,"conditions":[{"type":"Ready","status":"True"}]}}`,
		name, ip,
	)
}

func TestMultiClusterDiscovery_IdenticalPodNamesRemainDistinct(t *testing.T) {
	srvA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token-a" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(fakePodListJSON(
			readyWorkerPodJSON("worker-0", "10.10.0.1"),
			unreadyWorkerPodJSON("worker-unready", "10.10.0.2"),
			routerPodJSON("qwen-router-scheduler", "10.10.0.3"),
		))
	}))
	defer srvA.Close()

	srvB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token-b" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(fakePodListJSON(
			readyWorkerPodJSON("worker-0", "10.20.0.1"),
		))
	}))
	defer srvB.Close()

	base := config.Settings{
		Namespace:          "oscar-svc",
		ModelName:          "qwen2-5-05b-instruct",
		DefaultBackendPort: 8000,
	}
	clusters := []config.FederatedClusterConfig{
		{
			ClusterID:       "cluster-a",
			Namespace:       "oscar-svc",
			KubeAPIServer:   srvA.URL,
			KubeToken:       "token-a",
			KubeCAFile:      writeServerCAToFile(t, srvA, "cluster-a"),
			RoutableAddress: "203.0.113.10",
			RoutablePort:    8001,
		},
		{
			ClusterID:       "cluster-b",
			Namespace:       "oscar-svc",
			KubeAPIServer:   srvB.URL,
			KubeToken:       "token-b",
			KubeCAFile:      writeServerCAToFile(t, srvB, "cluster-b"),
			RoutableAddress: "203.0.113.20",
			RoutablePort:    8002,
		},
	}

	adapter := NewMultiClusterDiscoveryAdapter(base, clusters)
	res, err := adapter.DiscoverFederated(context.Background(), "qwen2-5-05b-instruct")
	if err != nil {
		t.Fatalf("DiscoverFederated failed: %v", err)
	}
	if res.HasPartialFailure() || res.AllFailed() {
		t.Fatalf("expected all clusters healthy, got %+v", res.Clusters)
	}
	if len(res.Endpoints) != 2 {
		t.Fatalf("expected 2 ready endpoints, got %d: %+v", len(res.Endpoints), res.Endpoints)
	}
	if res.Endpoints[0].Key() == res.Endpoints[1].Key() {
		t.Fatalf("expected distinct Keys for identical pod names, both were %q", res.Endpoints[0].Key())
	}
	if res.Endpoints[0].ClusterID != "cluster-a" || res.Endpoints[0].SocketAddress() != "203.0.113.10:8001" {
		t.Fatalf("unexpected cluster-a endpoint: %+v", res.Endpoints[0])
	}
	if res.Endpoints[1].ClusterID != "cluster-b" || res.Endpoints[1].SocketAddress() != "203.0.113.20:8002" {
		t.Fatalf("unexpected cluster-b endpoint: %+v", res.Endpoints[1])
	}
}

func TestMultiClusterDiscovery_CredentialIsolationAndNonLeakage(t *testing.T) {
	var mu sync.Mutex
	var authA, authB string

	srvA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authA = r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = w.Write(fakePodListJSON(readyWorkerPodJSON("worker-0", "10.10.0.1")))
	}))
	defer srvA.Close()

	srvB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authB = r.Header.Get("Authorization")
		mu.Unlock()
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer srvB.Close()

	const (
		secretA = "secret-token-cluster-a"
		secretB = "secret-token-cluster-b"
	)

	// Give Cluster B an unrelated untrusted CA to verify CA isolation too.
	untrustedCAForB := filepath.Join(t.TempDir(), "wrong-ca-for-b.crt")
	if err := os.WriteFile(untrustedCAForB, generateSelfSignedCAPEM(t, "untrusted-ca-b"), 0600); err != nil {
		t.Fatalf("write untrusted CA: %v", err)
	}
	adapter := NewMultiClusterDiscoveryAdapter(
		config.Settings{Namespace: "oscar-svc", ModelName: "qwen2-5-05b-instruct", DefaultBackendPort: 8000},
		[]config.FederatedClusterConfig{
			{
				ClusterID:       "cluster-a",
				KubeAPIServer:   srvA.URL,
				KubeToken:       secretA,
				KubeCAFile:      writeServerCAToFile(t, srvA, "ca-a"),
				RoutableAddress: "203.0.113.10",
			},
			{
				ClusterID:       "cluster-b",
				KubeAPIServer:   srvB.URL,
				KubeToken:       secretB,
				KubeCAFile:      untrustedCAForB,
				RoutableAddress: "203.0.113.20",
			},
		},
	)

	res, err := adapter.DiscoverFederated(context.Background(), "qwen2-5-05b-instruct")
	if err != nil {
		t.Fatalf("expected partial failure with nil error, got %v", err)
	}
	if !res.HasPartialFailure() {
		t.Fatalf("expected HasPartialFailure()=true, got %+v", res.Clusters)
	}
	mu.Lock()
	gotAuthA, gotAuthB := authA, authB
	mu.Unlock()
	if gotAuthA != "Bearer "+secretA {
		t.Fatalf("cluster-a received wrong Authorization header: %q", gotAuthA)
	}
	if gotAuthB != "" {
		t.Fatalf("expected TLS verification to reject cluster-b before sending token, got %q", gotAuthB)
	}
	summary := res.FailedClusterSummary()
	if strings.Contains(summary, secretA) || strings.Contains(summary, secretB) {
		t.Fatalf("error summary leaked credential: %q", summary)
	}
}

func TestMultiClusterDiscovery_PartialClusterFailurePreservesHealthyCluster(t *testing.T) {
	srvA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fakePodListJSON(readyWorkerPodJSON("worker-0", "10.10.0.1")))
	}))
	defer srvA.Close()

	srvB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "api error", http.StatusInternalServerError)
	}))
	defer srvB.Close()

	base := config.Settings{Namespace: "oscar-svc", ModelName: "qwen2-5-05b-instruct", DefaultBackendPort: 8000}
	clusters := []config.FederatedClusterConfig{
		{ClusterID: "cluster-a", KubeAPIServer: srvA.URL, KubeToken: "ta", KubeCAFile: writeServerCAToFile(t, srvA, "a"), RoutableAddress: "203.0.113.10"},
		{ClusterID: "cluster-b", KubeAPIServer: srvB.URL, KubeToken: "tb", KubeCAFile: writeServerCAToFile(t, srvB, "b"), RoutableAddress: "203.0.113.20"},
	}
	adapter := NewMultiClusterDiscoveryAdapter(base, clusters)

	eps, err := adapter.ListEndpoints(context.Background(), "qwen2-5-05b-instruct")
	if err != nil {
		t.Fatalf("ListEndpoints should keep healthy cluster on partial failure, got %v", err)
	}
	if len(eps) != 1 || eps[0].ClusterID != "cluster-a" {
		t.Fatalf("expected only cluster-a endpoint, got %+v", eps)
	}

	// Both clusters failing must return an error, never empty zero-replica success.
	allFail := NewMultiClusterDiscoveryAdapter(base, []config.FederatedClusterConfig{
		{ClusterID: "cluster-b", KubeAPIServer: srvB.URL, KubeToken: "tb", KubeCAFile: writeServerCAToFile(t, srvB, "b2"), RoutableAddress: "203.0.113.20"},
	})
	if _, err := allFail.ListEndpoints(context.Background(), "qwen2-5-05b-instruct"); err == nil {
		t.Fatal("expected error when all clusters fail discovery")
	}
}

func TestMultiClusterDiscovery_ContextCancellationTerminatesQueries(t *testing.T) {
	slowSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
			_, _ = w.Write(fakePodListJSON())
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()

	adapter := NewMultiClusterDiscoveryAdapter(
		config.Settings{Namespace: "oscar-svc", ModelName: "qwen2-5-05b-instruct", DefaultBackendPort: 8000},
		[]config.FederatedClusterConfig{
			{ClusterID: "slow", KubeAPIServer: slowSrv.URL, KubeToken: "tok", KubeCAFile: writeServerCAToFile(t, slowSrv, "slow"), RoutableAddress: "203.0.113.30"},
		},
	)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := adapter.DiscoverFederated(ctx, "qwen2-5-05b-instruct")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation error, got %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("expected prompt cancellation, took %v", elapsed)
	}
}

func TestMultiClusterDiscovery_ObserveLifecycleAggregatesAcrossClusters(t *testing.T) {
	srvA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fakePodListJSON(pendingWorkerPodJSON("w-pending")))
	}))
	defer srvA.Close()

	srvB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fakePodListJSON(readyWorkerPodJSON("w-ready", "10.20.0.1")))
	}))
	defer srvB.Close()

	adapter := NewMultiClusterDiscoveryAdapter(
		config.Settings{Namespace: "oscar-svc", ModelName: "qwen2-5-05b-instruct", DefaultBackendPort: 8000},
		[]config.FederatedClusterConfig{
			{ClusterID: "cluster-a", KubeAPIServer: srvA.URL, KubeToken: "ta", KubeCAFile: writeServerCAToFile(t, srvA, "a"), RoutableAddress: "203.0.113.10"},
			{ClusterID: "cluster-b", KubeAPIServer: srvB.URL, KubeToken: "tb", KubeCAFile: writeServerCAToFile(t, srvB, "b"), RoutableAddress: "203.0.113.20"},
		},
	)

	snap, err := adapter.ObserveLifecycle(context.Background(), "qwen2-5-05b-instruct")
	if err != nil {
		t.Fatalf("ObserveLifecycle failed: %v", err)
	}
	if snap.State != domain.WorkerLifecycleReady || snap.ReadyCount != 1 || snap.ProvisioningCount != 1 || snap.TotalCount != 2 {
		t.Fatalf("unexpected aggregated lifecycle snapshot: %+v", snap)
	}
}

func TestVerifyEndpointReachability(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer live.Close()

	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	closedAddr := strings.TrimPrefix(closed.URL, "http://")
	closed.Close()

	liveHostPort := strings.TrimPrefix(live.URL, "http://")
	epLive := domain.WorkerEndpoint{ClusterID: "cluster-a", Namespace: "oscar-svc", Name: "w-live", Address: strings.Split(liveHostPort, ":")[0]}
	_, _ = fmt.Sscanf(strings.Split(liveHostPort, ":")[1], "%d", &epLive.Port)

	epClosed := domain.WorkerEndpoint{ClusterID: "cluster-b", Namespace: "oscar-svc", Name: "w-closed", Address: strings.Split(closedAddr, ":")[0]}
	_, _ = fmt.Sscanf(strings.Split(closedAddr, ":")[1], "%d", &epClosed.Port)

	res := VerifyEndpointReachability(context.Background(), []domain.WorkerEndpoint{epLive, epClosed}, 300*time.Millisecond)
	if res[epLive.Key()] != nil {
		t.Fatalf("expected live endpoint reachable, got %v", res[epLive.Key()])
	}
	if res[epClosed.Key()] == nil {
		t.Fatalf("expected closed endpoint unreachable, got nil")
	}
}
