package oscar_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/oscar"
)

func TestControlPlaneAdapter_AuthHeadersAndTokenPrecedence(t *testing.T) {
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/system/info":
			_, _ = w.Write([]byte(`{"version":"4.4.0","git_commit":"d7053064"}`))
		case "/system/services":
			_, _ = w.Write([]byte(`[{"name":"qwen2-5-05b-instruct","cluster_id":"local","image":"vllm:cpu","cpu":"2.0","memory":"5.5Gi"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Basic auth when no token is set.
	basicAdapter := oscar.NewControlPlaneAdapter(config.Settings{
		OscarEndpoint:     srv.URL,
		OscarClusterID:    "local",
		OscarAuthUser:     "oscar",
		OscarAuthPassword: "secret-password",
	})
	info := basicAdapter.GetClusterInfo(context.Background())
	if !info.Connected || info.AdapterMode != "oscar-rest" {
		t.Fatalf("expected connected oscar-rest, got %+v", info)
	}
	if !strings.HasPrefix(seenAuth, "Basic ") {
		t.Fatalf("expected Basic auth header, got %q", seenAuth)
	}
	if len(info.RawServiceTable) != 1 || !strings.Contains(info.RawServiceTable[0], "qwen2-5-05b-instruct") {
		t.Fatalf("unexpected RawServiceTable: %+v", info.RawServiceTable)
	}

	// Bearer token takes precedence over Basic auth.
	bearerAdapter := oscar.NewControlPlaneAdapter(config.Settings{
		OscarEndpoint:     srv.URL,
		OscarClusterID:    "local",
		OscarAuthUser:     "oscar",
		OscarAuthPassword: "secret-password",
		OscarAuthToken:    "my-bearer-token",
	})
	info = bearerAdapter.GetClusterInfo(context.Background())
	if !info.Connected {
		t.Fatalf("expected connected bearer adapter, got %+v", info)
	}
	if seenAuth != "Bearer my-bearer-token" {
		t.Fatalf("expected Bearer token header, got %q", seenAuth)
	}
}

func TestControlPlaneAdapter_TLSVerification(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/system/info":
			_, _ = w.Write([]byte(`{"version":"4.4.0"}`))
		case "/system/services":
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	// Strict TLS rejects untrusted self-signed cert.
	strict := oscar.NewControlPlaneAdapter(config.Settings{
		OscarEndpoint:  srv.URL,
		OscarClusterID: "local",
		OscarVerifySSL: true,
	})
	info := strict.GetClusterInfo(context.Background())
	if info.Connected || info.AdapterMode != "oscar-rest-error" {
		t.Fatalf("expected TLS verification failure, got %+v", info)
	}

	// InsecureSkipVerify when OscarVerifySSL=false succeeds.
	insecure := oscar.NewControlPlaneAdapter(config.Settings{
		OscarEndpoint:  srv.URL,
		OscarClusterID: "local",
		OscarVerifySSL: false,
	})
	if got := insecure.GetClusterInfo(context.Background()); !got.Connected {
		t.Fatalf("expected insecure TLS connection to succeed, got %+v", got)
	}

	// Trusted CA via injected client succeeds.
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.RootCAs = pool
	tr.TLSClientConfig.InsecureSkipVerify = false
	trusted := oscar.NewControlPlaneAdapterWithHTTPClient(config.Settings{
		OscarEndpoint:  srv.URL,
		OscarClusterID: "local",
		OscarVerifySSL: true,
	}, &http.Client{Transport: tr})
	if got := trusted.GetClusterInfo(context.Background()); !got.Connected {
		t.Fatalf("expected trusted CA TLS connection to succeed, got %+v", got)
	}
}

func TestControlPlaneAdapter_ClusterMismatchAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/system/info":
			_, _ = w.Write([]byte(`{"version":"4.4.0"}`))
		case "/system/services":
			_, _ = w.Write([]byte(`[{"name":"svc-a","cluster_id":"other-cluster"}]`))
		case "/system/services/svc-a":
			_, _ = w.Write([]byte(`{"name":"svc-a","cluster_id":"other-cluster","image":"img"}`))
		case "/system/services/missing":
			w.WriteHeader(http.StatusNotFound)
		case "/system/services/boom":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal failure"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Empty endpoint fails clearly.
	empty := oscar.NewControlPlaneAdapter(config.Settings{OscarClusterID: "local"})
	if info := empty.GetClusterInfo(context.Background()); info.Connected || info.Error == "" {
		t.Fatalf("expected error for empty endpoint, got %+v", info)
	}

	adapter := oscar.NewControlPlaneAdapter(config.Settings{
		OscarEndpoint:     srv.URL,
		OscarClusterID:    "local",
		OscarAuthUser:     "oscar",
		OscarAuthPassword: "super-secret-password",
	})

	info := adapter.GetClusterInfo(context.Background())
	if info.Connected || info.AdapterMode != "oscar-rest-cluster-mismatch" {
		t.Fatalf("expected cluster mismatch, got %+v", info)
	}

	if _, err := adapter.GetService(context.Background(), "svc-a"); err == nil || !strings.Contains(err.Error(), "cluster mismatch") {
		t.Fatalf("expected cluster mismatch error on GetService, got %v", err)
	}
	if svc, err := adapter.GetService(context.Background(), "missing"); err != nil || svc != nil {
		t.Fatalf("expected (nil, nil) on 404, got (%+v, %v)", svc, err)
	}
	if _, err := adapter.GetService(context.Background(), "boom"); err == nil || strings.Contains(err.Error(), "super-secret-password") {
		t.Fatalf("expected non-leaking HTTP 500 error, got %v", err)
	}
}

func TestControlPlaneAdapter_ApplyScalingDecision(t *testing.T) {
	t.Run("no_op_makes_zero_http_calls", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		adapter := oscar.NewControlPlaneAdapter(config.Settings{OscarEndpoint: srv.URL, OscarClusterID: "local"})
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName: "qwen",
			Action:      domain.ScalingActionNoOp,
		}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if atomic.LoadInt32(&calls) != 0 {
			t.Fatalf("expected 0 HTTP calls for no_op, got %d", calls)
		}
	})

	t.Run("updates_model_serving_and_preserves_fields_and_is_idempotent", func(t *testing.T) {
		serviceJSON := map[string]any{
			"name":       "qwen2-5-05b-instruct",
			"cluster_id": "local",
			"token":      "keep-me-token",
			"script":     "#!/bin/sh\n",
			"model_serving": map[string]any{
				"llm_inference": map[string]any{
					"source":    "oci://example/model",
					"min_scale": 1,
					"max_scale": 2,
				},
			},
		}
		var putCalls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/system/services/qwen2-5-05b-instruct":
				_ = json.NewEncoder(w).Encode(serviceJSON)
			case r.Method == http.MethodPut && r.URL.Path == "/system/services":
				atomic.AddInt32(&putCalls, 1)
				var updated map[string]any
				if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
					t.Errorf("invalid PUT JSON: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if updated["token"] != "keep-me-token" || updated["script"] != "#!/bin/sh\n" {
					t.Errorf("PUT dropped existing fields: %+v", updated)
				}
				serviceJSON = updated
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		adapter := oscar.NewControlPlaneAdapter(config.Settings{OscarEndpoint: srv.URL, OscarClusterID: "local"})
		decision := domain.ScalingDecision{
			ServiceName:     "qwen2-5-05b-instruct",
			Action:          domain.ScalingActionScaleUp,
			CurrentReplicas: 1,
			DesiredReplicas: 3,
		}
		if err := adapter.ApplyScalingDecision(context.Background(), decision); err != nil {
			t.Fatalf("first ApplyScalingDecision failed: %v", err)
		}
		if atomic.LoadInt32(&putCalls) != 1 {
			t.Fatalf("expected 1 PUT call, got %d", putCalls)
		}

		// Calling again with identical desired replicas must be idempotent (0 extra PUTs).
		if err := adapter.ApplyScalingDecision(context.Background(), decision); err != nil {
			t.Fatalf("second ApplyScalingDecision failed: %v", err)
		}
		if atomic.LoadInt32(&putCalls) != 1 {
			t.Fatalf("expected idempotent retry to skip PUT (still 1), got %d", putCalls)
		}
	})

	t.Run("updates_synchronous_fallback_and_surfaces_http_errors", func(t *testing.T) {
		var sawSyncMin, sawSyncMax float64
		failPut := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/system/services/svc-sync":
				_, _ = w.Write([]byte(`{"name":"svc-sync","cluster_id":"local","synchronous":{"min_scale":0,"max_scale":0}}`))
			case r.Method == http.MethodGet && r.URL.Path == "/system/services/svc-wrong":
				_, _ = w.Write([]byte(`{"name":"svc-wrong","cluster_id":"remote","synchronous":{"min_scale":0,"max_scale":0}}`))
			case r.Method == http.MethodPut && r.URL.Path == "/system/services":
				if failPut {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte("put boom"))
					return
				}
				var payload map[string]any
				_ = json.NewDecoder(r.Body).Decode(&payload)
				sm := payload["synchronous"].(map[string]any)
				sawSyncMin = sm["min_scale"].(float64)
				sawSyncMax = sm["max_scale"].(float64)
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		adapter := oscar.NewControlPlaneAdapter(config.Settings{
			OscarEndpoint:     srv.URL,
			OscarClusterID:    "local",
			OscarAuthPassword: "do-not-leak-password",
		})
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "svc-sync",
			Action:          domain.ScalingActionScaleUp,
			DesiredReplicas: 2,
		}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if sawSyncMin != 2 || sawSyncMax != 2 {
			t.Fatalf("expected synchronous min/max=2/2, got %v/%v", sawSyncMin, sawSyncMax)
		}

		// Cluster mismatch must abort without PUT.
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "svc-wrong",
			Action:          domain.ScalingActionScaleUp,
			DesiredReplicas: 2,
		}); err == nil || !strings.Contains(err.Error(), "cluster mismatch") {
			t.Fatalf("expected cluster mismatch error, got %v", err)
		}

		// PUT failure surfaces error cleanly without leaking password.
		failPut = true
		err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "svc-sync",
			Action:          domain.ScalingActionScaleUp,
			DesiredReplicas: 3,
		})
		if err == nil || !strings.Contains(err.Error(), "HTTP 500") || strings.Contains(err.Error(), "do-not-leak-password") {
			t.Fatalf("expected non-leaking HTTP 500 error, got %v", err)
		}
	})
}
