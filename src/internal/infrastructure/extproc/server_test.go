package extproc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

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
	if report.Status != "ok" {
		t.Fatalf("expected status=ok when OSCAR connected and no error, got %q", report.Status)
	}
	if report.Autoscaler.TotalEvaluations != 0 {
		t.Fatalf("expected read-only GET /verify to leave TotalEvaluations=0, got %d", report.Autoscaler.TotalEvaluations)
	}
}

type disconnectedOscar struct{}

func (disconnectedOscar) GetClusterInfo(context.Context) domain.OscarClusterStatus {
	return domain.OscarClusterStatus{Connected: false, AdapterMode: "oscar-rest-error", Error: "connection refused"}
}

func (disconnectedOscar) GetService(context.Context, string) (*domain.OscarServiceSummary, error) {
	return nil, nil
}

func (disconnectedOscar) ApplyScalingDecision(context.Context, domain.ScalingDecision) error {
	return nil
}

func TestVerifyEndpointReportsDegradedWhenOscarDisconnected(t *testing.T) {
	settings := config.Settings{ModelName: "qwen2-5-05b-instruct", Namespace: "oscar-svc", RoutingMode: "composite_score"}
	picker := application.NewEndpointPickerService(staticWorkers{}, noMetrics{}, application.NewActiveSelector(domain.RoutingModeCompositeScore, 0))
	autoscaler := application.NewAutoscalerOrchestrator(settings.ModelName, staticWorkers{}, noMetrics{}, application.NewNoOpAutoscalerPolicy(), disconnectedOscar{})
	srv := NewServer(settings, picker, autoscaler)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/verify", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /verify status = %d, want 200", rec.Code)
	}
	var report VerificationReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode /verify failed: %v", err)
	}
	if report.Status != "degraded" && report.Status != "error" {
		t.Fatalf("expected degraded/error status when OSCAR disconnected, got %q", report.Status)
	}
}

func TestHealthAndProbeEndpoints(t *testing.T) {
	settings := config.Settings{ModelName: "qwen2-5-05b-instruct", Namespace: "oscar-svc", RoutingMode: "composite_score"}
	picker := application.NewEndpointPickerService(staticWorkers{}, noMetrics{}, application.NewActiveSelector(domain.RoutingModeCompositeScore, 0))
	autoscaler := application.NewAutoscalerOrchestrator(settings.ModelName, staticWorkers{}, noMetrics{}, application.NewNoOpAutoscalerPolicy(), verifyStubOscar{})
	srv := NewServer(settings, picker, autoscaler)

	tests := []struct {
		name       string
		method     string
		path       string
		grpcReady  bool
		wantCode   int
		wantStatus string
	}{
		{name: "healthz_ok", method: http.MethodGet, path: "/healthz", grpcReady: false, wantCode: http.StatusOK, wantStatus: "healthy"},
		{name: "livez_ok_before_grpc", method: http.MethodGet, path: "/livez", grpcReady: false, wantCode: http.StatusOK, wantStatus: "alive"},
		{name: "readyz_503_when_grpc_not_ready", method: http.MethodGet, path: "/readyz", grpcReady: false, wantCode: http.StatusServiceUnavailable, wantStatus: "not_ready"},
		{name: "readyz_200_when_grpc_ready", method: http.MethodGet, path: "/readyz", grpcReady: true, wantCode: http.StatusOK, wantStatus: "ready"},
		{name: "livez_method_not_allowed", method: http.MethodPost, path: "/livez", grpcReady: true, wantCode: http.StatusMethodNotAllowed},
		{name: "readyz_method_not_allowed", method: http.MethodPost, path: "/readyz", grpcReady: true, wantCode: http.StatusMethodNotAllowed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv.SetGRPCReady(tt.grpcReady)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
			if rec.Code != tt.wantCode {
				t.Fatalf("%s %s status = %d, want %d (body=%s)", tt.method, tt.path, rec.Code, tt.wantCode, rec.Body.String())
			}
			if tt.wantStatus != "" {
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode JSON failed: %v", err)
				}
				if body["status"] != tt.wantStatus {
					t.Fatalf("status field = %v, want %q", body["status"], tt.wantStatus)
				}
			}
		})
	}
}

func TestVerifyAndListenAndServe_NilGuards(t *testing.T) {
	settings := config.Settings{ModelName: "qwen2-5-05b-instruct", Namespace: "oscar-svc", RoutingMode: "composite_score"}
	picker := application.NewEndpointPickerService(staticWorkers{}, noMetrics{}, application.NewActiveSelector(domain.RoutingModeCompositeScore, 0))

	t.Run("verify_with_nil_autoscaler", func(t *testing.T) {
		srv := NewServer(settings, picker, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/verify", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /verify status = %d, want 200", rec.Code)
		}
		var rep VerificationReport
		if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode /verify failed: %v", err)
		}
		if rep.Status != "degraded" {
			t.Fatalf("expected degraded status when autoscaler is nil, got %q", rep.Status)
		}
	})

	t.Run("verify_with_nil_picker_and_autoscaler", func(t *testing.T) {
		srv := NewServer(settings, nil, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/verify", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /verify status = %d, want 200", rec.Code)
		}
	})

	t.Run("listen_and_serve_rejects_nil_picker", func(t *testing.T) {
		srv := NewServer(settings, nil, nil)
		if err := srv.ListenAndServe(); err == nil {
			t.Fatal("expected error when picker is nil")
		}
	})
}

func TestSimulateHandlerValidationAndUTF8Truncation(t *testing.T) {
	settings := config.Settings{ModelName: "qwen2-5-05b-instruct", Namespace: "oscar-svc", RoutingMode: "composite_score"}
	workers := staticWorkers{
		{Name: "worker-1", Address: "10.244.0.12", Port: 8000, ModelName: settings.ModelName, Ready: true},
	}
	picker := application.NewEndpointPickerService(workers, noMetrics{}, application.NewActiveSelector(domain.RoutingModeCompositeScore, 0))
	srv := NewServer(settings, picker, nil)

	t.Run("malformed_json_returns_400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/ext_proc/simulate", strings.NewReader("{bad-json"))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("oversized_body_returns_413", func(t *testing.T) {
		oversized := `{"prompt":"` + strings.Repeat("a", 64*1024+1) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/ext_proc/simulate", strings.NewReader(oversized))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("empty_body_succeeds", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/ext_proc/simulate", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("utf8_prompt_truncated_by_runes", func(t *testing.T) {
		prompt := strings.Repeat("é", 90) // 180 bytes, 90 runes
		truncated := truncatePromptPreview(prompt, 80)
		if !utf8.ValidString(truncated) {
			t.Fatalf("expected valid UTF-8 after truncation, got invalid bytes: %q", truncated)
		}
		if gotRunes := len([]rune(truncated)); gotRunes != 80 {
			t.Fatalf("expected 80 runes after truncation, got %d", gotRunes)
		}
		before := picker.GetVerificationState().TotalRequestsProcessed
		dec := srv.SimulateRequest(context.Background(), SimulateRequestPayload{Prompt: prompt})
		if dec.SelectedEndpoint == "" {
			t.Fatalf("expected valid decision, got %+v", dec)
		}
		state := picker.GetVerificationState()
		if state.TotalRequestsProcessed != before+1 {
			t.Fatalf("expected %d processed requests, got %d", before+1, state.TotalRequestsProcessed)
		}
	})
}
