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

	t.Run("updates_model_serving_within_bounds_tracks_annotations_and_is_idempotent", func(t *testing.T) {
		serviceJSON := map[string]any{
			"name":       "qwen2-5-05b-instruct",
			"cluster_id": "local",
			"token":      "keep-me-token",
			"script":     "#!/bin/sh\n",
			"annotations": map[string]any{
				"user.example/keep": "yes",
			},
			"model_serving": map[string]any{
				"llm_inference": map[string]any{
					"source":    "oci://example/model",
					"min_scale": 1,
					"max_scale": 4,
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
				anns, _ := updated["annotations"].(map[string]any)
				if anns["user.example/keep"] != "yes" {
					t.Errorf("PUT dropped user annotation: %+v", updated["annotations"])
				}
				serviceJSON = updated
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		adapter := oscar.NewControlPlaneAdapter(config.Settings{OscarEndpoint: srv.URL, OscarClusterID: "local"})
		scaleUp := domain.ScalingDecision{
			ServiceName:     "qwen2-5-05b-instruct",
			Action:          domain.ScalingActionScaleUp,
			CurrentReplicas: 1,
			DesiredReplicas: 2,
		}
		if err := adapter.ApplyScalingDecision(context.Background(), scaleUp); err != nil {
			t.Fatalf("first ApplyScalingDecision failed: %v", err)
		}
		if atomic.LoadInt32(&putCalls) != 1 {
			t.Fatalf("expected 1 PUT call, got %d", putCalls)
		}
		llm := serviceJSON["model_serving"].(map[string]any)["llm_inference"].(map[string]any)
		if llm["min_scale"].(float64) != 2 || llm["max_scale"].(float64) != 4 {
			t.Fatalf("expected min_scale=2 and untouched max_scale=4, got %+v", llm)
		}
		anns := serviceJSON["annotations"].(map[string]any)
		if anns["oscar-inferencemesh.io/base-min-scale"] != "1" || anns["oscar-inferencemesh.io/last-applied-min-scale"] != "2" {
			t.Fatalf("unexpected tracking annotations after scale_up: %+v", anns)
		}

		// Calling again with identical desired replicas must be idempotent (0 extra PUTs).
		if err := adapter.ApplyScalingDecision(context.Background(), scaleUp); err != nil {
			t.Fatalf("second ApplyScalingDecision failed: %v", err)
		}
		if atomic.LoadInt32(&putCalls) != 1 {
			t.Fatalf("expected idempotent retry to skip PUT (still 1), got %d", putCalls)
		}

		// GetService must still report true base min_replicas=1 (no ratchet!).
		summary, err := adapter.GetService(context.Background(), "qwen2-5-05b-instruct")
		if err != nil || summary == nil {
			t.Fatalf("GetService failed: summary=%+v err=%v", summary, err)
		}
		if !summary.ScaleBoundsConfigured || summary.MinReplicas != 1 || summary.MaxReplicas != 4 || summary.CurrentMinScale != 2 || summary.ScaleSource != "model_serving.llm_inference" {
			t.Fatalf("unexpected live scale bounds after scale_up: %+v", summary)
		}

		// Scaling back down to base min=1 removes tracking annotations while preserving user annotations.
		scaleDown := domain.ScalingDecision{
			ServiceName:     "qwen2-5-05b-instruct",
			Action:          domain.ScalingActionScaleDown,
			CurrentReplicas: 2,
			DesiredReplicas: 1,
		}
		if err := adapter.ApplyScalingDecision(context.Background(), scaleDown); err != nil {
			t.Fatalf("scaleDown ApplyScalingDecision failed: %v", err)
		}
		if atomic.LoadInt32(&putCalls) != 2 {
			t.Fatalf("expected 2 PUT calls total, got %d", putCalls)
		}
		anns = serviceJSON["annotations"].(map[string]any)
		if _, exists := anns["oscar-inferencemesh.io/base-min-scale"]; exists {
			t.Fatalf("expected base-min-scale annotation removed at base floor, got %+v", anns)
		}
		if _, exists := anns["oscar-inferencemesh.io/last-applied-min-scale"]; exists {
			t.Fatalf("expected last-applied-min-scale annotation removed at base floor, got %+v", anns)
		}
		if anns["user.example/keep"] != "yes" {
			t.Fatalf("expected user annotation preserved, got %+v", anns)
		}
	})

	t.Run("rejects_out_of_bounds_and_unconfigured_services_without_put", func(t *testing.T) {
		var putCalls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/system/services/svc-bounded":
				_, _ = w.Write([]byte(`{"name":"svc-bounded","cluster_id":"local","model_serving":{"llm_inference":{"min_scale":1,"max_scale":2}}}`))
			case r.Method == http.MethodGet && r.URL.Path == "/system/services/svc-nobounds":
				_, _ = w.Write([]byte(`{"name":"svc-nobounds","cluster_id":"local","image":"vllm:cpu"}`))
			case r.Method == http.MethodPut && r.URL.Path == "/system/services":
				atomic.AddInt32(&putCalls, 1)
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		adapter := oscar.NewControlPlaneAdapter(config.Settings{OscarEndpoint: srv.URL, OscarClusterID: "local"})
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "svc-bounded",
			Action:          domain.ScalingActionScaleUp,
			DesiredReplicas: 3,
		}); err == nil || !strings.Contains(err.Error(), "exceeds OSCAR max_scale") {
			t.Fatalf("expected max_scale rejection error, got %v", err)
		}
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "svc-bounded",
			Action:          domain.ScalingActionScaleDown,
			DesiredReplicas: 0,
		}); err == nil || !strings.Contains(err.Error(), "below OSCAR min_scale") {
			t.Fatalf("expected min_scale rejection error, got %v", err)
		}
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "svc-nobounds",
			Action:          domain.ScalingActionScaleUp,
			DesiredReplicas: 1,
		}); err == nil || !strings.Contains(err.Error(), "no min_scale/max_scale") {
			t.Fatalf("expected unconfigured bounds error, got %v", err)
		}
		if atomic.LoadInt32(&putCalls) != 0 {
			t.Fatalf("expected 0 PUT calls when rejecting out-of-bounds/unconfigured scaling, got %d", putCalls)
		}
	})

	t.Run("updates_synchronous_fallback_and_surfaces_http_errors", func(t *testing.T) {
		var sawSyncMin, sawSyncMax float64
		failPut := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/system/services/svc-sync":
				_, _ = w.Write([]byte(`{"name":"svc-sync","cluster_id":"local","synchronous":{"min_scale":0,"max_scale":4}}`))
			case r.Method == http.MethodGet && r.URL.Path == "/system/services/svc-sync-zero":
				_, _ = w.Write([]byte(`{"name":"svc-sync-zero","cluster_id":"local","synchronous":{"min_scale":0,"max_scale":0}}`))
			case r.Method == http.MethodGet && r.URL.Path == "/system/services/svc-wrong":
				_, _ = w.Write([]byte(`{"name":"svc-wrong","cluster_id":"remote","synchronous":{"min_scale":0,"max_scale":4}}`))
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
		if sawSyncMin != 2 || sawSyncMax != 4 {
			t.Fatalf("expected synchronous min/max=2/4 (max untouched), got %v/%v", sawSyncMin, sawSyncMax)
		}

		// max_scale=0 must reject DesiredReplicas=2.
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "svc-sync-zero",
			Action:          domain.ScalingActionScaleUp,
			DesiredReplicas: 2,
		}); err == nil || !strings.Contains(err.Error(), "exceeds OSCAR max_scale") {
			t.Fatalf("expected max_scale=0 rejection, got %v", err)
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

func TestControlPlaneAdapter_GetServiceScaleBoundsAndHotReload(t *testing.T) {
	serviceMap := map[string]map[string]any{
		"llm-omitempty": {
			"name":       "llm-omitempty",
			"cluster_id": "local",
			"model_serving": map[string]any{
				"llm_inference": map[string]any{"max_scale": 4}, // min_scale omitted (0)
			},
		},
		"expose-svc": {
			"name":       "expose-svc",
			"cluster_id": "local",
			"expose":     map[string]any{"min_scale": 1, "max_scale": 5},
		},
		"sync-svc": {
			"name":        "sync-svc",
			"cluster_id":  "local",
			"synchronous": map[string]any{"min_scale": 0, "max_scale": 3},
		},
		"unconfigured": {
			"name":       "unconfigured",
			"cluster_id": "local",
			"image":      "vllm:cpu",
		},
		"hot-svc": {
			"name":       "hot-svc",
			"cluster_id": "local",
			"annotations": map[string]any{
				"oscar-inferencemesh.io/base-min-scale":         "1",
				"oscar-inferencemesh.io/last-applied-min-scale": "2",
			},
			"model_serving": map[string]any{
				"llm_inference": map[string]any{"min_scale": 2, "max_scale": 4},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/system/services/")
		svc, ok := serviceMap[name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(svc)
	}))
	defer srv.Close()

	adapter := oscar.NewControlPlaneAdapter(config.Settings{OscarEndpoint: srv.URL, OscarClusterID: "local"})

	// 1. Sources & omitempty handling.
	cases := []struct {
		name   string
		wantOK bool
		min    int
		max    int
		curMin int
		source string
	}{
		{"llm-omitempty", true, 0, 4, 0, "model_serving.llm_inference"},
		{"expose-svc", true, 1, 5, 1, "expose"},
		{"sync-svc", true, 0, 3, 0, "synchronous"},
		{"unconfigured", false, 0, 0, 0, ""},
		{"hot-svc", true, 1, 4, 2, "model_serving.llm_inference"},
	}
	for _, tc := range cases {
		got, err := adapter.GetService(context.Background(), tc.name)
		if err != nil || got == nil {
			t.Fatalf("GetService(%s) failed: got=%+v err=%v", tc.name, got, err)
		}
		if got.ScaleBoundsConfigured != tc.wantOK || got.MinReplicas != tc.min || got.MaxReplicas != tc.max ||
			got.CurrentMinScale != tc.curMin || got.ScaleSource != tc.source {
			t.Fatalf("GetService(%s) = %+v, want ok=%v min=%d max=%d curMin=%d source=%q",
				tc.name, got, tc.wantOK, tc.min, tc.max, tc.curMin, tc.source)
		}
	}

	// 2. External live edit of min_scale (2 -> 3) overrides stale annotations.
	llm := serviceMap["hot-svc"]["model_serving"].(map[string]any)["llm_inference"].(map[string]any)
	llm["min_scale"] = 3
	got, err := adapter.GetService(context.Background(), "hot-svc")
	if err != nil || got.MinReplicas != 3 || got.MaxReplicas != 4 {
		t.Fatalf("expected hot-reload min_scale=3, got %+v (err=%v)", got, err)
	}

	// 3. External live edit lowering min_scale (3 -> 0).
	llm["min_scale"] = 0
	got, err = adapter.GetService(context.Background(), "hot-svc")
	if err != nil || got.MinReplicas != 0 || got.MaxReplicas != 4 {
		t.Fatalf("expected hot-reload min_scale=0, got %+v (err=%v)", got, err)
	}

	// 4. External live edit raising and lowering max_scale (4 -> 6, then 4 -> 1 below baseMin=2).
	llm["min_scale"] = 2
	llm["max_scale"] = 6
	serviceMap["hot-svc"]["annotations"] = map[string]any{
		"oscar-inferencemesh.io/base-min-scale":         "2",
		"oscar-inferencemesh.io/last-applied-min-scale": "2",
	}
	got, err = adapter.GetService(context.Background(), "hot-svc")
	if err != nil || got.MinReplicas != 2 || got.MaxReplicas != 6 {
		t.Fatalf("expected hot-reload max_scale=6, got %+v (err=%v)", got, err)
	}
	llm["max_scale"] = 1
	got, err = adapter.GetService(context.Background(), "hot-svc")
	if err != nil || got.MinReplicas != 1 || got.MaxReplicas != 1 {
		t.Fatalf("expected clamped bounds [1,1] when max_scale lowered below min_scale, got %+v (err=%v)", got, err)
	}

	// 5. FDL re-apply stripping annotations adopts the fresh min_scale/max_scale immediately.
	delete(serviceMap["hot-svc"], "annotations")
	llm["min_scale"] = 0
	llm["max_scale"] = 5
	got, err = adapter.GetService(context.Background(), "hot-svc")
	if err != nil || got.MinReplicas != 0 || got.MaxReplicas != 5 {
		t.Fatalf("expected FDL re-apply bounds [0,5], got %+v (err=%v)", got, err)
	}
}

func TestControlPlaneAdapter_OscarV4KServeSchemaAndDefaultFallbacks(t *testing.T) {
	t.Run("kserve_block_takes_precedence_over_default_expose_and_synchronous", func(t *testing.T) {
		serviceJSON := map[string]any{
			"name":        "qwen2-5-05b-instruct",
			"cluster_id":  "local",
			"synchronous": map[string]any{"min_scale": 0, "max_scale": 0},
			"expose":      map[string]any{"min_scale": 0, "max_scale": 0},
			"annotations": map[string]any{"user.example/keep": "v1"},
			"kserve": map[string]any{
				"type":        "llm_inference",
				"storage_uri": "oci://ghcr.io/grycap/kserve-qwen2-5-05b-instruct:latest",
				"min_scale":   1,
				"max_scale":   4,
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
				serviceJSON = updated
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		adapter := oscar.NewControlPlaneAdapter(config.Settings{OscarEndpoint: srv.URL, OscarClusterID: "local"})

		// Initial read picks kserve [1,4] rather than expose 0/0.
		got, err := adapter.GetService(context.Background(), "qwen2-5-05b-instruct")
		if err != nil || got == nil {
			t.Fatalf("GetService failed: got=%+v err=%v", got, err)
		}
		if !got.ScaleBoundsConfigured || got.ScaleSource != "kserve" || got.MinReplicas != 1 || got.MaxReplicas != 4 {
			t.Fatalf("unexpected kserve bounds: %+v", got)
		}

		// Scale up 1 -> 2 mutates only kserve.min_scale + tracking annotations.
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "qwen2-5-05b-instruct",
			Action:          domain.ScalingActionScaleUp,
			CurrentReplicas: 1,
			DesiredReplicas: 2,
		}); err != nil {
			t.Fatalf("scale up failed: %v", err)
		}
		ks := serviceJSON["kserve"].(map[string]any)
		exp := serviceJSON["expose"].(map[string]any)
		syn := serviceJSON["synchronous"].(map[string]any)
		if ks["min_scale"].(float64) != 2 || ks["max_scale"].(float64) != 4 {
			t.Fatalf("unexpected kserve after scale_up: %+v", ks)
		}
		if exp["min_scale"].(float64) != 0 || exp["max_scale"].(float64) != 0 ||
			syn["min_scale"].(float64) != 0 || syn["max_scale"].(float64) != 0 {
			t.Fatalf("expose/synchronous should remain untouched: expose=%+v sync=%+v", exp, syn)
		}

		// GetService still exposes base floor=1 (no ratchet).
		got, err = adapter.GetService(context.Background(), "qwen2-5-05b-instruct")
		if err != nil || got.MinReplicas != 1 || got.MaxReplicas != 4 || got.CurrentMinScale != 2 {
			t.Fatalf("expected no-ratchet [1,4] with current=2, got %+v (err=%v)", got, err)
		}

		// External edit to kserve.min_scale and kserve.max_scale hot-reloads immediately.
		ks["min_scale"] = 3
		ks["max_scale"] = 6
		got, err = adapter.GetService(context.Background(), "qwen2-5-05b-instruct")
		if err != nil || got.MinReplicas != 3 || got.MaxReplicas != 6 {
			t.Fatalf("expected hot-reload [3,6], got %+v (err=%v)", got, err)
		}

		// Scale down back to base floor clears tracking annotations while preserving user annotations.
		ks["min_scale"] = 2
		ks["max_scale"] = 4
		serviceJSON["annotations"] = map[string]any{
			"user.example/keep":                             "v1",
			"oscar-inferencemesh.io/base-min-scale":         "1",
			"oscar-inferencemesh.io/last-applied-min-scale": "2",
		}
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "qwen2-5-05b-instruct",
			Action:          domain.ScalingActionScaleDown,
			CurrentReplicas: 2,
			DesiredReplicas: 1,
		}); err != nil {
			t.Fatalf("scale down to floor failed: %v", err)
		}
		anns := serviceJSON["annotations"].(map[string]any)
		if _, exists := anns["oscar-inferencemesh.io/base-min-scale"]; exists {
			t.Fatalf("expected base-min-scale cleared at floor, got %+v", anns)
		}
		if _, exists := anns["oscar-inferencemesh.io/last-applied-min-scale"]; exists {
			t.Fatalf("expected last-applied-min-scale cleared at floor, got %+v", anns)
		}
		if anns["user.example/keep"] != "v1" || atomic.LoadInt32(&putCalls) != 2 {
			t.Fatalf("unexpected annotations=%+v putCalls=%d", anns, atomic.LoadInt32(&putCalls))
		}
	})

	t.Run("kserve_omitempty_defaults_and_expose_synchronous_zero_fallback", func(t *testing.T) {
		services := map[string]map[string]any{
			"kserve-only-max": {
				"name":       "kserve-only-max",
				"cluster_id": "local",
				"kserve":     map[string]any{"type": "llm_inference", "max_scale": 4},
			},
			"kserve-llm-defaults": {
				"name":       "kserve-llm-defaults",
				"cluster_id": "local",
				"kserve":     map[string]any{"type": "llm_inference"},
			},
			"kserve-inf-defaults": {
				"name":       "kserve-inf-defaults",
				"cluster_id": "local",
				"kserve":     map[string]any{"type": "inference"},
			},
			"sync-configured": {
				"name":        "sync-configured",
				"cluster_id":  "local",
				"expose":      map[string]any{"min_scale": 0, "max_scale": 0},
				"synchronous": map[string]any{"min_scale": 0, "max_scale": 4},
			},
			"both-zero": {
				"name":        "both-zero",
				"cluster_id":  "local",
				"expose":      map[string]any{"min_scale": 0, "max_scale": 0},
				"synchronous": map[string]any{"min_scale": 0, "max_scale": 0},
			},
		}
		var putCalls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut {
				atomic.AddInt32(&putCalls, 1)
				w.WriteHeader(http.StatusOK)
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/system/services/")
			svc, ok := services[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(svc)
		}))
		defer srv.Close()

		adapter := oscar.NewControlPlaneAdapter(config.Settings{OscarEndpoint: srv.URL, OscarClusterID: "local"})
		cases := []struct {
			name   string
			wantOK bool
			min    int
			max    int
			source string
		}{
			{"kserve-only-max", true, 0, 4, "kserve"},
			{"kserve-llm-defaults", true, 1, 1, "kserve"},
			{"kserve-inf-defaults", true, 0, 1, "kserve"},
			{"sync-configured", true, 0, 4, "synchronous"},
			{"both-zero", false, 0, 0, ""},
		}
		for _, tc := range cases {
			got, err := adapter.GetService(context.Background(), tc.name)
			if err != nil || got == nil {
				t.Fatalf("GetService(%s) failed: got=%+v err=%v", tc.name, got, err)
			}
			if got.ScaleBoundsConfigured != tc.wantOK || got.MinReplicas != tc.min || got.MaxReplicas != tc.max || got.ScaleSource != tc.source {
				t.Fatalf("GetService(%s) = %+v, want ok=%v min=%d max=%d source=%q", tc.name, got, tc.wantOK, tc.min, tc.max, tc.source)
			}
		}

		// both-zero must be rejected with 0 PUTs.
		if err := adapter.ApplyScalingDecision(context.Background(), domain.ScalingDecision{
			ServiceName:     "both-zero",
			Action:          domain.ScalingActionScaleUp,
			DesiredReplicas: 1,
		}); err == nil || !strings.Contains(err.Error(), "no min_scale/max_scale") {
			t.Fatalf("expected unconfigured error for both-zero, got %v", err)
		}
		if atomic.LoadInt32(&putCalls) != 0 {
			t.Fatalf("expected 0 PUTs for both-zero, got %d", atomic.LoadInt32(&putCalls))
		}
	})

	t.Run("empty_kserve_does_not_shadow_and_null_scale_keys_preserve_defaults", func(t *testing.T) {
		services := map[string]map[string]any{
			"empty-kserve-with-model-serving": {
				"name":       "empty-kserve-with-model-serving",
				"cluster_id": "local",
				"kserve":     map[string]any{},
				"model_serving": map[string]any{
					"llm_inference": map[string]any{"min_scale": 1, "max_scale": 4},
				},
			},
			"empty-kserve-with-expose": {
				"name":       "empty-kserve-with-expose",
				"cluster_id": "local",
				"kserve":     map[string]any{},
				"expose":     map[string]any{"min_scale": 1, "max_scale": 3},
			},
			"empty-kserve-with-sync": {
				"name":        "empty-kserve-with-sync",
				"cluster_id":  "local",
				"kserve":      map[string]any{},
				"synchronous": map[string]any{"min_scale": 0, "max_scale": 5},
			},
			"empty-kserve-alone": {
				"name":       "empty-kserve-alone",
				"cluster_id": "local",
				"kserve":     map[string]any{},
			},
			"kserve-llm-null-bounds": {
				"name":       "kserve-llm-null-bounds",
				"cluster_id": "local",
				"kserve": map[string]any{
					"type":      "llm_inference",
					"min_scale": nil,
					"max_scale": nil,
				},
			},
			"kserve-llm-null-min-set-max": {
				"name":       "kserve-llm-null-min-set-max",
				"cluster_id": "local",
				"kserve": map[string]any{
					"type":      "llm_inference",
					"min_scale": nil,
					"max_scale": 4,
				},
			},
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name := strings.TrimPrefix(r.URL.Path, "/system/services/")
			svc, ok := services[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(svc)
		}))
		defer srv.Close()

		adapter := oscar.NewControlPlaneAdapter(config.Settings{OscarEndpoint: srv.URL, OscarClusterID: "local"})
		cases := []struct {
			name   string
			wantOK bool
			min    int
			max    int
			source string
		}{
			{"empty-kserve-with-model-serving", true, 1, 4, "model_serving.llm_inference"},
			{"empty-kserve-with-expose", true, 1, 3, "expose"},
			{"empty-kserve-with-sync", true, 0, 5, "synchronous"},
			{"empty-kserve-alone", false, 0, 0, ""},
			{"kserve-llm-null-bounds", true, 1, 1, "kserve"},
			{"kserve-llm-null-min-set-max", true, 0, 4, "kserve"},
		}
		for _, tc := range cases {
			got, err := adapter.GetService(context.Background(), tc.name)
			if err != nil || got == nil {
				t.Fatalf("GetService(%s) failed: got=%+v err=%v", tc.name, got, err)
			}
			if got.ScaleBoundsConfigured != tc.wantOK || got.MinReplicas != tc.min || got.MaxReplicas != tc.max || got.ScaleSource != tc.source {
				t.Fatalf("GetService(%s) = %+v, want ok=%v min=%d max=%d source=%q", tc.name, got, tc.wantOK, tc.min, tc.max, tc.source)
			}
		}
	})
}
