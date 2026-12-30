package k8s

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
)

func TestParsePodsJSON_FiltersLabelsReadinessAndTerminating(t *testing.T) {
	adapter := NewEndpointDiscoveryAdapter(config.Settings{
		Namespace:          "oscar-svc",
		ModelName:          "qwen2-5-05b-instruct",
		DefaultBackendPort: 8000,
	})

	payload := `{
		"items": [
			{
				"metadata": {
					"name": "qwen2-5-05b-instruct-kserve-worker-abc",
					"labels": {
						"app.kubernetes.io/component": "llminferenceservice-workload",
						"app.kubernetes.io/name": "qwen2-5-05b-instruct",
						"kserve.io/component": "workload"
					}
				},
				"status": {
					"phase": "Running",
					"podIP": "10.42.0.11",
					"conditions": [{"type": "Ready", "status": "True"}]
				}
			},
			{
				"metadata": {
					"name": "qwen2-5-05b-instruct-kserve-worker-crashing",
					"labels": {
						"app.kubernetes.io/component": "llminferenceservice-workload",
						"app.kubernetes.io/name": "qwen2-5-05b-instruct",
						"kserve.io/component": "workload"
					}
				},
				"status": {
					"phase": "Running",
					"podIP": "10.42.0.12",
					"conditions": [{"type": "Ready", "status": "False"}]
				}
			},
			{
				"metadata": {
					"name": "qwen2-5-05b-instruct-kserve-worker-terminating",
					"deletionTimestamp": "2026-11-14T10:00:00Z",
					"labels": {
						"app.kubernetes.io/component": "llminferenceservice-workload",
						"app.kubernetes.io/name": "qwen2-5-05b-instruct",
						"kserve.io/component": "workload"
					}
				},
				"status": {
					"phase": "Running",
					"podIP": "10.42.0.13",
					"conditions": [{"type": "Ready", "status": "True"}]
				}
			},
			{
				"metadata": {
					"name": "qwen2-5-05b-instruct-kserve-router-scheduler-xyz",
					"labels": {
						"app.kubernetes.io/component": "llminferenceservice-router-scheduler",
						"app.kubernetes.io/name": "qwen2-5-05b-instruct"
					}
				},
				"status": {
					"phase": "Running",
					"podIP": "10.42.0.14",
					"conditions": [{"type": "Ready", "status": "True"}]
				}
			},
			{
				"metadata": {
					"name": "qwen2-5-05b-instruct-impostor-by-name-only",
					"labels": {
						"app.kubernetes.io/component": "llminferenceservice-workload",
						"app.kubernetes.io/name": "qwen2-5-05b-instruct-v2"
					}
				},
				"status": {
					"phase": "Running",
					"podIP": "10.42.0.15",
					"conditions": [{"type": "Ready", "status": "True"}]
				}
			},
			{
				"metadata": {
					"name": "oscar-inferencemesh-epp-7f8d9",
					"labels": {
						"app.kubernetes.io/name": "oscar-inferencemesh-epp",
						"app.kubernetes.io/part-of": "oscar-inferencemesh",
						"model": "qwen2-5-05b-instruct"
					}
				},
				"status": {
					"phase": "Running",
					"podIP": "10.42.0.16",
					"conditions": [{"type": "Ready", "status": "True"}]
				}
			},
			{
				"metadata": {
					"name": "worker-via-oscar-app-label",
					"labels": {
						"oscar-app": "qwen2-5-05b-instruct"
					}
				},
				"status": {
					"phase": "Running",
					"podIP": "10.42.0.17",
					"conditions": [{"type": "Ready", "status": "True"}]
				}
			}
		]
	}`

	endpoints, err := adapter.parsePodsJSON([]byte(payload), "qwen2-5-05b-instruct")
	if err != nil {
		t.Fatalf("unexpected error parsing pods: %v", err)
	}
	if len(endpoints) != 2 {
		t.Fatalf("expected exactly 2 ready matching workers, got %d: %+v", len(endpoints), endpoints)
	}
	if endpoints[0].Name != "qwen2-5-05b-instruct-kserve-worker-abc" || endpoints[0].Address != "10.42.0.11" || endpoints[0].Port != 8000 {
		t.Fatalf("unexpected first endpoint: %+v", endpoints[0])
	}
	if endpoints[1].Name != "worker-via-oscar-app-label" || endpoints[1].Address != "10.42.0.17" {
		t.Fatalf("unexpected second endpoint: %+v", endpoints[1])
	}
}

func TestListEndpoints_InClusterPropagatesErrorWithoutKubectlFallback(t *testing.T) {
	adapter := NewEndpointDiscoveryAdapter(config.Settings{
		Namespace:          "oscar-svc",
		ModelName:          "qwen2-5-05b-instruct",
		DefaultBackendPort: 8000,
	})

	kubectlCalled := false
	adapter.readToken = func() ([]byte, error) {
		return []byte("sa-token\n"), nil
	}
	adapter.inClusterFetch = func(_ context.Context, url, token string) ([]byte, error) {
		if token != "sa-token" {
			t.Fatalf("expected trimmed token, got %q", token)
		}
		if !strings.Contains(url, "/namespaces/oscar-svc/pods") {
			t.Fatalf("unexpected API url: %s", url)
		}
		return nil, errors.New("kubernetes API returned HTTP 403")
	}
	adapter.kubectlFetch = func(_ context.Context, _ string) ([]byte, error) {
		kubectlCalled = true
		return nil, nil
	}

	endpoints, err := adapter.ListEndpoints(context.Background(), "")
	if err == nil {
		t.Fatal("expected error when in-cluster discovery fails")
	}
	if len(endpoints) != 0 {
		t.Fatalf("expected no endpoints on failure, got %+v", endpoints)
	}
	if kubectlCalled {
		t.Fatal("expected in-cluster failure not to silently fall back to kubectl")
	}
}

func TestListEndpoints_KubectlFallbackWhenNoTokenAndPropagatesError(t *testing.T) {
	adapter := NewEndpointDiscoveryAdapter(config.Settings{
		Namespace:          "oscar-svc",
		ModelName:          "qwen2-5-05b-instruct",
		DefaultBackendPort: 8000,
	})

	adapter.readToken = func() ([]byte, error) {
		return nil, os.ErrNotExist
	}
	adapter.kubectlFetch = func(_ context.Context, ns string) ([]byte, error) {
		if ns != "oscar-svc" {
			t.Fatalf("expected namespace oscar-svc, got %s", ns)
		}
		return nil, errors.New("kubectl exec failed")
	}

	if _, err := adapter.ListEndpoints(context.Background(), "qwen2-5-05b-instruct"); err == nil {
		t.Fatal("expected error when kubectl discovery fails")
	}
}

func TestListEndpoints_TokenPermissionErrorSurfacedWithoutKubectlFallback(t *testing.T) {
	adapter := NewEndpointDiscoveryAdapter(config.Settings{
		Namespace:          "oscar-svc",
		ModelName:          "qwen2-5-05b-instruct",
		DefaultBackendPort: 8000,
	})
	kubectlCalled := false
	adapter.readToken = func() ([]byte, error) {
		return nil, os.ErrPermission
	}
	adapter.kubectlFetch = func(_ context.Context, _ string) ([]byte, error) {
		kubectlCalled = true
		return nil, nil
	}

	if _, err := adapter.ListEndpoints(context.Background(), "qwen2-5-05b-instruct"); err == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected permission error, got %v", err)
	}
	if kubectlCalled {
		t.Fatal("expected permission error not to fall back to kubectl")
	}

	if _, err := adapter.ListConnectedModels(context.Background()); err == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected ListConnectedModels permission error, got %v", err)
	}
	if _, err := adapter.ObserveLifecycle(context.Background(), "qwen2-5-05b-instruct"); err == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected ObserveLifecycle permission error, got %v", err)
	}
	if kubectlCalled {
		t.Fatal("expected permission errors not to fall back to kubectl")
	}
}

func TestDefaultInClusterFetch_ReusesConnectionAndRebuildsOnCARotation(t *testing.T) {
	var newConns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sa-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	otherCAPEM := generateSelfSignedCAPEM(t, "rotated-untrusted-ca")
	activeCA := caPEM

	adapter := NewEndpointDiscoveryAdapter(config.Settings{
		Namespace:          "oscar-svc",
		ModelName:          "qwen2-5-05b-instruct",
		DefaultBackendPort: 8000,
	})
	adapter.readCACert = func() ([]byte, error) { return activeCA, nil }

	for i := 0; i < 3; i++ {
		if _, err := adapter.defaultInClusterFetch(context.Background(), srv.URL+"/api/v1/namespaces/oscar-svc/pods", "sa-token"); err != nil {
			t.Fatalf("call %d failed: %v", i, err)
		}
	}
	if got := newConns.Load(); got != 1 {
		t.Fatalf("expected 1 reused TLS connection across 3 calls, got %d", got)
	}

	// Rotating CA bytes must rebuild TLS config (untrusted CA is now rejected).
	activeCA = otherCAPEM
	if _, err := adapter.defaultInClusterFetch(context.Background(), srv.URL+"/api/v1/namespaces/oscar-svc/pods", "sa-token"); err == nil {
		t.Fatal("expected request to fail after rotating to untrusted CA")
	}
}

func TestListEndpoints_InvalidJSONReturnsError(t *testing.T) {
	adapter := NewEndpointDiscoveryAdapter(config.Settings{
		Namespace: "oscar-svc",
		ModelName: "qwen2-5-05b-instruct",
	})
	adapter.readToken = func() ([]byte, error) {
		return nil, os.ErrNotExist
	}
	adapter.kubectlFetch = func(_ context.Context, _ string) ([]byte, error) {
		return []byte("{not-json"), nil
	}

	if _, err := adapter.ListEndpoints(context.Background(), ""); err == nil {
		t.Fatal("expected JSON unmarshal error")
	}
}

func generateSelfSignedCAPEM(t *testing.T, commonName string) []byte {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatalf("generate serial: %v", err)
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestDefaultInClusterFetch_TLSVerification(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sa-token" {
			http.Error(w, "missing bearer token", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/forbidden" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	srvCert := srv.Certificate()
	if srvCert == nil {
		t.Fatal("expected TLS server certificate")
	}
	trustedCAPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvCert.Raw})
	untrustedCAPEM := generateSelfSignedCAPEM(t, "untrusted-ca")

	tests := []struct {
		name        string
		path        string
		readCA      func() ([]byte, error)
		wantErr     bool
		errContains string
		wantBody    string
	}{
		{
			name: "trusted_ca_succeeds",
			path: "/api/v1/namespaces/oscar-svc/pods",
			readCA: func() ([]byte, error) {
				return trustedCAPEM, nil
			},
			wantBody: `{"items":[]}`,
		},
		{
			name: "untrusted_ca_rejected",
			path: "/api/v1/namespaces/oscar-svc/pods",
			readCA: func() ([]byte, error) {
				return untrustedCAPEM, nil
			},
			wantErr: true,
		},
		{
			name: "missing_ca_returns_error",
			path: "/api/v1/namespaces/oscar-svc/pods",
			readCA: func() ([]byte, error) {
				return nil, os.ErrNotExist
			},
			wantErr:     true,
			errContains: "read kubernetes service-account CA",
		},
		{
			name: "invalid_pem_returns_error",
			path: "/api/v1/namespaces/oscar-svc/pods",
			readCA: func() ([]byte, error) {
				return []byte("not-a-valid-pem"), nil
			},
			wantErr:     true,
			errContains: "parse kubernetes service-account CA",
		},
		{
			name: "non_ok_status_returns_error",
			path: "/forbidden",
			readCA: func() ([]byte, error) {
				return trustedCAPEM, nil
			},
			wantErr:     true,
			errContains: "HTTP 403",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adapter := NewEndpointDiscoveryAdapter(config.Settings{
				Namespace:          "oscar-svc",
				ModelName:          "qwen2-5-05b-instruct",
				DefaultBackendPort: 8000,
			})
			adapter.readCACert = tt.readCA

			got, err := adapter.defaultInClusterFetch(context.Background(), srv.URL+tt.path, "sa-token")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got body %q", string(got))
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("expected error containing %q, got %v", tt.errContains, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(got) != tt.wantBody {
				t.Fatalf("got body %q, want %q", string(got), tt.wantBody)
			}
		})
	}
}

func TestObserveLifecycle_ClassifiesAllStates(t *testing.T) {
	adapter := NewEndpointDiscoveryAdapter(config.Settings{
		Namespace:          "oscar-svc",
		ModelName:          "qwen2-5-05b-instruct",
		DefaultBackendPort: 8000,
	})
	adapter.readToken = func() ([]byte, error) { return nil, os.ErrNotExist }

	podsJSON := `{
		"items": [
			{"metadata":{"name":"w-pending","labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Pending"}},
			{"metadata":{"name":"w-loading","labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Running","podIP":"10.0.0.2","conditions":[{"type":"Ready","status":"False"}]}},
			{"metadata":{"name":"w-failed","labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Running","containerStatuses":[{"name":"main","state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}},
			{"metadata":{"name":"w-ready","labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"workload"}},"status":{"phase":"Running","podIP":"10.0.0.4","conditions":[{"type":"Ready","status":"True"}]}},
			{"metadata":{"name":"qwen2-5-05b-instruct-router-scheduler","labels":{"app.kubernetes.io/name":"qwen2-5-05b-instruct","kserve.io/component":"router-scheduler"}},"status":{"phase":"Running","podIP":"10.0.0.5","conditions":[{"type":"Ready","status":"True"}]}}
		]
	}`
	adapter.kubectlFetch = func(context.Context, string) ([]byte, error) { return []byte(podsJSON), nil }

	snap, err := adapter.ObserveLifecycle(context.Background(), "qwen2-5-05b-instruct")
	if err != nil {
		t.Fatalf("ObserveLifecycle failed: %v", err)
	}
	if snap.State != "ready" || snap.ReadyCount != 1 || snap.ModelLoadingCount != 1 || snap.ProvisioningCount != 1 || snap.FailedCount != 1 || snap.TotalCount != 4 {
		t.Fatalf("unexpected lifecycle snapshot: %+v", snap)
	}

	eps, err := adapter.ListEndpoints(context.Background(), "qwen2-5-05b-instruct")
	if err != nil {
		t.Fatalf("ListEndpoints failed: %v", err)
	}
	if len(eps) != 1 || eps[0].Name != "w-ready" {
		t.Fatalf("ListEndpoints must return only ready worker w-ready, got %+v", eps)
	}
}

func TestListConnectedModels(t *testing.T) {
	tests := []struct {
		name      string
		inCluster bool
		responses map[string]struct {
			status int
			body   string
			err    error
		}
		wantModels  []string
		wantErr     bool
		errContains string
	}{
		{
			name:      "discovers_dedupes_and_sorts_from_routes_and_pools",
			inCluster: true,
			responses: map[string]struct {
				status int
				body   string
				err    error
			}{
				"aigatewayroutes": {
					status: http.StatusOK,
					body: `{
						"items": [
							{
								"metadata": {"name": "qwen-route", "labels": {"oscar-inferencemesh.io/model": "qwen-label-fallback"}},
								"spec": {"rules": [{"matches": [{"headers": [{"name": "x-ai-eg-model", "value": "qwen2-5-05b-instruct"}]}]}]}
							},
							{
								"metadata": {"name": "label-only-route", "labels": {"oscar-inferencemesh.io/model": "mistral-7b"}},
								"spec": {"rules": []}
							},
							{
								"metadata": {"name": "terminating-route", "deletionTimestamp": "2026-12-28T22:00:00Z", "labels": {"oscar-inferencemesh.io/model": "deleted-model"}},
								"spec": {"rules": [{"matches": [{"headers": [{"name": "x-ai-eg-model", "value": "deleted-model"}]}]}]}
							}
						]
					}`,
				},
				"inferencepools": {
					status: http.StatusOK,
					body: `{
						"items": [
							{
								"metadata": {"name": "qwen-pool", "labels": {"oscar-inferencemesh.io/model": "qwen2-5-05b-instruct"}},
								"spec": {"endpointPickerRef": {"name": "oscar-inferencemesh-epp"}, "selector": {"matchLabels": {"app.kubernetes.io/name": "qwen2-5-05b-instruct"}}}
							},
							{
								"metadata": {"name": "gemma-pool"},
								"spec": {"endpointPickerRef": {"name": "oscar-inferencemesh-epp"}, "selector": {"matchLabels": {"app.kubernetes.io/name": "gemma-2b"}}}
							},
							{
								"metadata": {"name": "foreign-pool", "labels": {"oscar-inferencemesh.io/model": "ignored-foreign"}},
								"spec": {"endpointPickerRef": {"name": "other-epp"}, "selector": {"matchLabels": {"app.kubernetes.io/name": "ignored-foreign"}}}
							},
							{
								"metadata": {"name": "terminating-pool", "deletionTimestamp": "2026-12-28T22:00:00Z", "labels": {"oscar-inferencemesh.io/model": "deleted-pool-model"}},
								"spec": {"endpointPickerRef": {"name": "oscar-inferencemesh-epp"}}
							},
							{
								"metadata": {"name": "managed-pool", "labels": {"app.kubernetes.io/part-of": "oscar-inferencemesh"}},
								"spec": {"selector": {"matchLabels": {"app.kubernetes.io/name": "llama-3-1-8b"}}}
							}
						]
					}`,
				},
			},
			wantModels: []string{"gemma-2b", "llama-3-1-8b", "mistral-7b", "qwen2-5-05b-instruct"},
		},
		{
			name:      "both_crds_missing_404_returns_empty_slice",
			inCluster: true,
			responses: map[string]struct {
				status int
				body   string
				err    error
			}{
				"aigatewayroutes": {status: http.StatusNotFound, body: "not found"},
				"inferencepools":  {status: http.StatusNotFound, body: "not found"},
			},
			wantModels: []string{},
		},
		{
			name:      "one_crd_404_other_crd_200_succeeds",
			inCluster: true,
			responses: map[string]struct {
				status int
				body   string
				err    error
			}{
				"aigatewayroutes": {status: http.StatusNotFound, body: "not found"},
				"inferencepools": {
					status: http.StatusOK,
					body:   `{"items":[{"metadata":{"name":"qwen-pool","labels":{"oscar-inferencemesh.io/model":"qwen2-5-05b-instruct"}},"spec":{"endpointPickerRef":{"name":"oscar-inferencemesh-epp"}}}]}`,
				},
			},
			wantModels: []string{"qwen2-5-05b-instruct"},
		},
		{
			name:      "empty_items_returns_empty_slice",
			inCluster: true,
			responses: map[string]struct {
				status int
				body   string
				err    error
			}{
				"aigatewayroutes": {status: http.StatusOK, body: `{"items":[]}`},
				"inferencepools":  {status: http.StatusOK, body: `{"items":[]}`},
			},
			wantModels: []string{},
		},
		{
			name:      "forbidden_403_returns_error",
			inCluster: true,
			responses: map[string]struct {
				status int
				body   string
				err    error
			}{
				"aigatewayroutes": {status: http.StatusForbidden, body: "forbidden"},
				"inferencepools":  {status: http.StatusOK, body: `{"items":[]}`},
			},
			wantErr:     true,
			errContains: "403",
		},
		{
			name:      "server_500_returns_error",
			inCluster: true,
			responses: map[string]struct {
				status int
				body   string
				err    error
			}{
				"aigatewayroutes": {status: http.StatusOK, body: `{"items":[]}`},
				"inferencepools":  {status: http.StatusInternalServerError, body: "boom"},
			},
			wantErr:     true,
			errContains: "500",
		},
		{
			name:      "kubectl_mode_ignores_missing_crd_and_parses_routes",
			inCluster: false,
			responses: map[string]struct {
				status int
				body   string
				err    error
			}{
				"aigatewayroutes": {
					body: `{"items":[{"metadata":{"name":"r1"},"spec":{"rules":[{"matches":[{"headers":[{"name":"x-ai-eg-model","value":"qwen2-5-05b-instruct"}]}]}]}}]}`,
				},
				"inferencepools": {
					err: errors.New(`the server doesn't have a resource type "inferencepools"`),
				},
			},
			wantModels: []string{"qwen2-5-05b-instruct"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adapter := NewEndpointDiscoveryAdapter(config.Settings{
				Namespace:          "oscar-svc",
				DefaultBackendPort: 8000,
			})
			if tt.inCluster {
				adapter.readToken = func() ([]byte, error) { return []byte("sa-token"), nil }
				adapter.inClusterFetch = func(_ context.Context, rawURL, _ string) ([]byte, error) {
					for key, resp := range tt.responses {
						if strings.Contains(rawURL, "/"+key) {
							if resp.err != nil {
								return nil, resp.err
							}
							if resp.status != http.StatusOK {
								return nil, &k8sHTTPStatusError{StatusCode: resp.status}
							}
							return []byte(resp.body), nil
						}
					}
					return nil, errors.New("unexpected url: " + rawURL)
				}
			} else {
				adapter.readToken = func() ([]byte, error) { return nil, os.ErrNotExist }
				adapter.kubectlResourceFetch = func(_ context.Context, resource, _ string) ([]byte, error) {
					for key, resp := range tt.responses {
						if strings.HasPrefix(resource, key) {
							if resp.err != nil {
								return nil, resp.err
							}
							return []byte(resp.body), nil
						}
					}
					return nil, errors.New("unexpected resource: " + resource)
				}
			}

			got, err := adapter.ListConnectedModels(context.Background())
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got models=%v", got)
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("expected error containing %q, got %v", tt.errContains, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tt.wantModels) {
				t.Fatalf("got models %v, want %v", got, tt.wantModels)
			}
			for i := range got {
				if got[i] != tt.wantModels[i] {
					t.Fatalf("got models[%d]=%q, want %q (all=%v)", i, got[i], tt.wantModels[i], got)
				}
			}
		})
	}
}
