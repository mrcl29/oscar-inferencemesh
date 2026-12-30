package k8s

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
)

func TestKServeWorkloadScaler_InCluster(t *testing.T) {
	tests := []struct {
		name           string
		serviceName    string
		desired        int
		v2GetStatus    int
		v2GetBody      string
		v2PatchStatus  int
		v1GetStatus    int
		v1GetBody      string
		v1PatchStatus  int
		wantPatchCount int
		wantPatchPath  string
		wantPatchBody  string
		wantErr        bool
		errContains    string
	}{
		{
			name:           "scales_0_to_1_on_v1alpha2",
			serviceName:    "qwen2-5-05b-instruct",
			desired:        1,
			v2GetStatus:    http.StatusOK,
			v2GetBody:      `{"spec":{"replicas":0}}`,
			v2PatchStatus:  http.StatusOK,
			wantPatchCount: 1,
			wantPatchPath:  "/apis/serving.kserve.io/v1alpha2/namespaces/oscar-svc/llminferenceservices/qwen2-5-05b-instruct",
			wantPatchBody:  `{"spec":{"replicas":1}}`,
		},
		{
			name:           "scales_1_to_0_on_v1alpha2",
			serviceName:    "qwen2-5-05b-instruct",
			desired:        0,
			v2GetStatus:    http.StatusOK,
			v2GetBody:      `{"spec":{"replicas":1}}`,
			v2PatchStatus:  http.StatusOK,
			wantPatchCount: 1,
			wantPatchPath:  "/apis/serving.kserve.io/v1alpha2/namespaces/oscar-svc/llminferenceservices/qwen2-5-05b-instruct",
			wantPatchBody:  `{"spec":{"replicas":0}}`,
		},
		{
			name:           "scales_1_to_2_on_v1alpha2",
			serviceName:    "qwen2-5-05b-instruct",
			desired:        2,
			v2GetStatus:    http.StatusOK,
			v2GetBody:      `{"spec":{"replicas":1}}`,
			v2PatchStatus:  http.StatusOK,
			wantPatchCount: 1,
			wantPatchPath:  "/apis/serving.kserve.io/v1alpha2/namespaces/oscar-svc/llminferenceservices/qwen2-5-05b-instruct",
			wantPatchBody:  `{"spec":{"replicas":2}}`,
		},
		{
			name:           "idempotent_when_explicit_zero_matches_zero",
			serviceName:    "qwen2-5-05b-instruct",
			desired:        0,
			v2GetStatus:    http.StatusOK,
			v2GetBody:      `{"spec":{"replicas":0}}`,
			wantPatchCount: 0,
		},
		{
			name:           "idempotent_when_replicas_match_desired",
			serviceName:    "qwen2-5-05b-instruct",
			desired:        2,
			v2GetStatus:    http.StatusOK,
			v2GetBody:      `{"spec":{"replicas":2}}`,
			wantPatchCount: 0,
		},
		{
			name:           "patches_when_spec_replicas_omitted_and_desired_zero",
			serviceName:    "qwen2-5-05b-instruct",
			desired:        0,
			v2GetStatus:    http.StatusOK,
			v2GetBody:      `{"spec":{}}`,
			v2PatchStatus:  http.StatusOK,
			wantPatchCount: 1,
			wantPatchPath:  "/apis/serving.kserve.io/v1alpha2/namespaces/oscar-svc/llminferenceservices/qwen2-5-05b-instruct",
			wantPatchBody:  `{"spec":{"replicas":0}}`,
		},
		{
			name:           "falls_back_to_v1alpha1_when_v1alpha2_returns_404",
			serviceName:    "qwen2-5-05b-instruct",
			desired:        1,
			v2GetStatus:    http.StatusNotFound,
			v1GetStatus:    http.StatusOK,
			v1GetBody:      `{"spec":{"replicas":0}}`,
			v1PatchStatus:  http.StatusOK,
			wantPatchCount: 1,
			wantPatchPath:  "/apis/serving.kserve.io/v1alpha1/namespaces/oscar-svc/llminferenceservices/qwen2-5-05b-instruct",
			wantPatchBody:  `{"spec":{"replicas":1}}`,
		},
		{
			name:        "returns_not_found_when_both_versions_404",
			serviceName: "missing-model",
			desired:     1,
			v2GetStatus: http.StatusNotFound,
			v1GetStatus: http.StatusNotFound,
			wantErr:     true,
			errContains: "LLMInferenceService",
		},
		{
			name:        "forbidden_403_on_get_does_not_leak_token",
			serviceName: "qwen2-5-05b-instruct",
			desired:     1,
			v2GetStatus: http.StatusForbidden,
			wantErr:     true,
			errContains: "403",
		},
		{
			name:           "server_500_on_patch_does_not_leak_token",
			serviceName:    "qwen2-5-05b-instruct",
			desired:        2,
			v2GetStatus:    http.StatusOK,
			v2GetBody:      `{"spec":{"replicas":1}}`,
			v2PatchStatus:  http.StatusInternalServerError,
			wantPatchCount: 1,
			wantPatchPath:  "/apis/serving.kserve.io/v1alpha2/namespaces/oscar-svc/llminferenceservices/qwen2-5-05b-instruct",
			wantPatchBody:  `{"spec":{"replicas":2}}`,
			wantErr:        true,
			errContains:    "500",
		},
		{
			name:        "rejects_empty_service_name_without_http_calls",
			serviceName: "   ",
			desired:     1,
			wantErr:     true,
			errContains: "empty",
		},
		{
			name:        "rejects_negative_replicas_without_http_calls",
			serviceName: "qwen2-5-05b-instruct",
			desired:     -1,
			wantErr:     true,
			errContains: "non-negative",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const secretToken = "super-secret-sa-token-xyz"
			var mu sync.Mutex
			var patchCalls int
			var lastPatchPath, lastPatchBody, lastPatchContentType, lastAuth string

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				lastAuth = r.Header.Get("Authorization")
				mu.Unlock()

				isV2 := strings.Contains(r.URL.Path, "/v1alpha2/")
				isV1 := strings.Contains(r.URL.Path, "/v1alpha1/")

				switch r.Method {
				case http.MethodGet:
					if isV2 {
						w.WriteHeader(tt.v2GetStatus)
						_, _ = w.Write([]byte(tt.v2GetBody))
						return
					}
					if isV1 {
						w.WriteHeader(tt.v1GetStatus)
						_, _ = w.Write([]byte(tt.v1GetBody))
						return
					}
				case http.MethodPatch:
					body, _ := io.ReadAll(r.Body)
					mu.Lock()
					patchCalls++
					lastPatchPath = r.URL.Path
					lastPatchBody = string(body)
					lastPatchContentType = r.Header.Get("Content-Type")
					mu.Unlock()
					if isV2 {
						w.WriteHeader(tt.v2PatchStatus)
						return
					}
					if isV1 {
						w.WriteHeader(tt.v1PatchStatus)
						return
					}
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()

			caPEM := pem.EncodeToMemory(&pem.Block{
				Type:  "CERTIFICATE",
				Bytes: srv.Certificate().Raw,
			})

			scaler := NewKServeWorkloadScaler(config.Settings{Namespace: "oscar-svc"})
			scaler.apiServerURL = srv.URL
			scaler.readToken = func() ([]byte, error) { return []byte(secretToken), nil }
			scaler.readCACert = func() ([]byte, error) { return caPEM, nil }

			err := scaler.ScaleWorkload(context.Background(), tt.serviceName, tt.desired)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if strings.Contains(err.Error(), secretToken) {
					t.Fatalf("error leaked bearer token: %v", err)
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("expected error containing %q, got %v", tt.errContains, err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			mu.Lock()
			gotPatches := patchCalls
			gotPath := lastPatchPath
			gotBody := lastPatchBody
			gotCT := lastPatchContentType
			gotAuth := lastAuth
			mu.Unlock()

			if gotPatches != tt.wantPatchCount {
				t.Fatalf("patch count = %d, want %d", gotPatches, tt.wantPatchCount)
			}
			if tt.wantPatchCount > 0 {
				if gotPath != tt.wantPatchPath {
					t.Fatalf("patch path = %q, want %q", gotPath, tt.wantPatchPath)
				}
				if gotBody != tt.wantPatchBody {
					t.Fatalf("patch body = %q, want %q", gotBody, tt.wantPatchBody)
				}
				if gotCT != "application/merge-patch+json" {
					t.Fatalf("patch Content-Type = %q, want application/merge-patch+json", gotCT)
				}
				if gotAuth != "Bearer "+secretToken {
					t.Fatalf("Authorization = %q, want Bearer token", gotAuth)
				}
			}
		})
	}
}

func TestKServeWorkloadScaler_KubectlFallback(t *testing.T) {
	t.Run("skips_patch_when_replicas_match", func(t *testing.T) {
		var commands []string
		scaler := NewKServeWorkloadScaler(config.Settings{Namespace: "oscar-svc"})
		scaler.readToken = func() ([]byte, error) { return nil, os.ErrNotExist }
		scaler.runKubectl = func(_ context.Context, args ...string) ([]byte, error) {
			commands = append(commands, strings.Join(args, " "))
			if args[0] == "get" {
				return []byte(`{"spec":{"replicas":0}}`), nil
			}
			return []byte("patched"), nil
		}

		if err := scaler.ScaleWorkload(context.Background(), "qwen2-5-05b-instruct", 0); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(commands) != 1 || !strings.HasPrefix(commands[0], "get ") {
			t.Fatalf("expected only get command when replicas already match, got %v", commands)
		}
	})

	t.Run("patches_when_replicas_differ", func(t *testing.T) {
		var commands []string
		scaler := NewKServeWorkloadScaler(config.Settings{Namespace: "oscar-svc"})
		scaler.readToken = func() ([]byte, error) { return nil, os.ErrNotExist }
		scaler.runKubectl = func(_ context.Context, args ...string) ([]byte, error) {
			commands = append(commands, strings.Join(args, " "))
			if args[0] == "get" {
				return []byte(`{"spec":{"replicas":0}}`), nil
			}
			return []byte("patched"), nil
		}

		if err := scaler.ScaleWorkload(context.Background(), "qwen2-5-05b-instruct", 1); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(commands) != 2 {
			t.Fatalf("expected get + patch commands, got %v", commands)
		}
		want := `patch llminferenceservice qwen2-5-05b-instruct -n oscar-svc --type=merge -p {"spec":{"replicas":1}}`
		if commands[1] != want {
			t.Fatalf("patch command = %q, want %q", commands[1], want)
		}
	})
}

func TestKServeWorkloadScaler_TokenPermissionErrorAndConnectionReuse(t *testing.T) {
	t.Run("surfaces_permission_error_without_kubectl_fallback", func(t *testing.T) {
		kubectlCalled := false
		scaler := NewKServeWorkloadScaler(config.Settings{Namespace: "oscar-svc"})
		scaler.readToken = func() ([]byte, error) { return nil, os.ErrPermission }
		scaler.runKubectl = func(_ context.Context, _ ...string) ([]byte, error) {
			kubectlCalled = true
			return nil, nil
		}

		err := scaler.ScaleWorkload(context.Background(), "qwen2-5-05b-instruct", 1)
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("expected permission error, got %v", err)
		}
		if kubectlCalled {
			t.Fatal("expected permission error not to fall back to kubectl")
		}
	})

	t.Run("reuses_tls_connection_across_get_and_patch", func(t *testing.T) {
		var newConns atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"spec":{"replicas":1}}`))
			case http.MethodPatch:
				w.WriteHeader(http.StatusOK)
			}
		}))
		srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				newConns.Add(1)
			}
		}
		srv.StartTLS()
		defer srv.Close()

		caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		scaler := NewKServeWorkloadScaler(config.Settings{Namespace: "oscar-svc"})
		scaler.apiServerURL = srv.URL
		scaler.readToken = func() ([]byte, error) { return []byte("tok"), nil }
		scaler.readCACert = func() ([]byte, error) { return caPEM, nil }

		if err := scaler.ScaleWorkload(context.Background(), "qwen2-5-05b-instruct", 2); err != nil {
			t.Fatalf("ScaleWorkload failed: %v", err)
		}
		if got := newConns.Load(); got != 1 {
			t.Fatalf("expected 1 reused TLS connection across GET+PATCH, got %d", got)
		}
	})
}
