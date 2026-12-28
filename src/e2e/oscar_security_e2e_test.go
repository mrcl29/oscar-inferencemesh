//go:build e2e

package e2e_test

import (
	"context"
	"crypto/x509"
	"net/http"
	"strings"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/oscar"
)

func TestE2E_05_OscarControlPlaneAndSecurity(t *testing.T) {
	services := map[string]map[string]any{
		"qwen2-5-05b-instruct": {
			"name":       "qwen2-5-05b-instruct",
			"cluster_id": "local",
			"image":      "ghcr.io/grycap/kserve-vllm-openai-cpu:v0.22.1",
			"cpu":        "2.0",
			"memory":     "5.5Gi",
			"token":      "keep-token",
			"script":     "#!/bin/sh\n",
			"model_serving": map[string]any{
				"llm_inference": map[string]any{
					"source":    "oci://example/model",
					"min_scale": 1,
					"max_scale": 2,
				},
			},
		},
	}
	mock := newMockOscarServer(t, true, "local", services)

	// 1. Strict TLS rejects untrusted self-signed cert.
	strict := oscar.NewControlPlaneAdapter(config.Settings{
		OscarEndpoint:     mock.server.URL,
		OscarClusterID:    "local",
		OscarVerifySSL:    true,
		OscarAuthUser:     "oscar",
		OscarAuthPassword: "e2e-password",
	})
	if info := strict.GetClusterInfo(context.Background()); info.Connected {
		t.Fatalf("expected strict TLS to reject untrusted cert, got %+v", info)
	}

	// 2. Trusted CA + Bearer token precedence succeeds.
	pool := x509.NewCertPool()
	pool.AddCert(mock.server.Certificate())
	tr := mock.server.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.RootCAs = pool
	tr.TLSClientConfig.InsecureSkipVerify = false
	trusted := oscar.NewControlPlaneAdapterWithHTTPClient(config.Settings{
		OscarEndpoint:     mock.server.URL,
		OscarClusterID:    "local",
		OscarVerifySSL:    true,
		OscarAuthUser:     "oscar",
		OscarAuthPassword: "e2e-password",
		OscarAuthToken:    "e2e-bearer-token",
	}, &http.Client{Transport: tr})

	info := trusted.GetClusterInfo(context.Background())
	if !info.Connected || info.AdapterMode != "oscar-rest" {
		t.Fatalf("expected connected oscar-rest, got %+v", info)
	}
	if mock.getLastAuth() != "Bearer e2e-bearer-token" {
		t.Fatalf("expected Bearer auth precedence, got %q", mock.getLastAuth())
	}

	// 3. Idempotent scale_up within [min_scale, max_scale] preserves fields and skips duplicate PUT;
	// exceeding max_scale fails closed with 0 extra PUTs.
	dec := domain.ScalingDecision{
		ServiceName:     "qwen2-5-05b-instruct",
		Action:          domain.ScalingActionScaleUp,
		CurrentReplicas: 1,
		DesiredReplicas: 2,
	}
	if err := trusted.ApplyScalingDecision(context.Background(), dec); err != nil {
		t.Fatalf("first ApplyScalingDecision failed: %v", err)
	}
	if err := trusted.ApplyScalingDecision(context.Background(), dec); err != nil {
		t.Fatalf("second ApplyScalingDecision failed: %v", err)
	}
	if mock.getPutCalls() != 1 {
		t.Fatalf("expected exactly 1 PUT (idempotent retry), got %d", mock.getPutCalls())
	}
	overMax := domain.ScalingDecision{
		ServiceName:     "qwen2-5-05b-instruct",
		Action:          domain.ScalingActionScaleUp,
		CurrentReplicas: 2,
		DesiredReplicas: 3,
	}
	if err := trusted.ApplyScalingDecision(context.Background(), overMax); err == nil || !strings.Contains(err.Error(), "exceeds OSCAR max_scale") {
		t.Fatalf("expected max_scale rejection error, got %v", err)
	}
	if mock.getPutCalls() != 1 {
		t.Fatalf("exceeding max_scale must not issue PUT, got %d PUT calls", mock.getPutCalls())
	}

	// 4. Cluster ID mismatch aborts without mutating.
	mismatch := oscar.NewControlPlaneAdapterWithHTTPClient(config.Settings{
		OscarEndpoint:  mock.server.URL,
		OscarClusterID: "different-cluster",
		OscarVerifySSL: true,
	}, &http.Client{Transport: tr})
	if err := mismatch.ApplyScalingDecision(context.Background(), dec); err == nil || !strings.Contains(err.Error(), "cluster mismatch") {
		t.Fatalf("expected cluster mismatch error, got %v", err)
	}
	if mock.getPutCalls() != 1 {
		t.Fatalf("cluster mismatch must not issue PUT, got %d PUT calls", mock.getPutCalls())
	}
}
