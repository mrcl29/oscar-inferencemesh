package extproc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/application"
	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

type verifyStubOscar struct{}

func (verifyStubOscar) GetClusterInfo(context.Context) domain.OscarClusterStatus {
	return domain.OscarClusterStatus{
		Connected:   true,
		ClusterID:   "local",
		Endpoint:    "http://oscar.oscar.svc.cluster.local:8080",
		AdapterMode: "oscar-rest",
	}
}

func (verifyStubOscar) GetService(_ context.Context, name string) (*domain.OscarServiceSummary, error) {
	return &domain.OscarServiceSummary{
		Name:      name,
		Image:     "vllm:cpu",
		CPU:       "2.0",
		Memory:    "5.5Gi",
		ClusterID: "local",
	}, nil
}

func (verifyStubOscar) ApplyScalingDecision(context.Context, domain.ScalingDecision) error {
	return nil
}

func TestVerifyEndpointDoesNotLeakOscarCredentials(t *testing.T) {
	settings := config.Settings{
		HTTPHost:          "127.0.0.1",
		HTTPPort:          9091,
		GRPCExtProcPort:   9002,
		ModelName:         "qwen2-5-05b-instruct",
		Namespace:         "oscar-svc",
		RoutingMode:       "composite_score",
		OscarEndpoint:     "http://oscar.oscar.svc.cluster.local:8080",
		OscarClusterID:    "local",
		OscarAuthUser:     "secret-oscar-user",
		OscarAuthPassword: "secret-oscar-password",
		OscarAuthToken:    "secret-oscar-bearer",
	}

	workers := staticWorkers{
		{Name: "worker-1", Address: "10.244.0.12", Port: 8000, ModelName: settings.ModelName, Ready: true},
	}
	picker := application.NewEndpointPickerService(workers, noMetrics{}, application.NewActiveSelector(domain.RoutingModeCompositeScore, 0))
	autoscaler := application.NewAutoscalerOrchestrator(
		settings.ModelName,
		workers,
		noMetrics{},
		application.NewNoOpAutoscalerPolicy(),
		verifyStubOscar{},
	)

	srv := NewServer(settings, picker, autoscaler)
	req := httptest.NewRequest(http.MethodGet, "/verify", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /verify status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, secret := range []string{"secret-oscar-user", "secret-oscar-password", "secret-oscar-bearer"} {
		if strings.Contains(body, secret) {
			t.Fatalf("GET /verify leaked credential %q:\n%s", secret, body)
		}
	}

	var report VerificationReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatalf("failed to decode /verify JSON: %v", err)
	}
	if report.Autoscaler.OscarCluster.AdapterMode != "oscar-rest" || !report.Autoscaler.OscarCluster.Connected {
		t.Fatalf("unexpected oscar cluster status: %+v", report.Autoscaler.OscarCluster)
	}
}
