// Package extproc provides the gRPC ExternalProcessor and HTTP verification/simulation
// servers for the OSCAR InferenceMesh Endpoint Picker (EPP), supporting configurable
// active and pass-through routing modes.
package extproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/application"
	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
)

// VerificationReport aggregates the current health, routing mode, picker, and
// autoscaler state of the EPP and OSCAR connector (for active or pass-through modes).
type VerificationReport struct {
	Component               string                                  `json:"component"`
	Status                  string                                  `json:"status"`
	Mode                    string                                  `json:"mode"`
	Config                  config.Settings                         `json:"config"`
	Picker                  application.PickerVerificationState     `json:"picker"`
	Autoscaler              application.AutoscalerVerificationState `json:"autoscaler"`
	LatestReconciliation    domain.ScalingDecision                  `json:"latest_reconciliation"`
	SimulatedRoutingOutcome *domain.RoutingDecision                 `json:"simulated_routing_decision,omitempty"`
}

// SimulateRequestPayload defines the JSON payload accepted by POST /v1/ext_proc/simulate.
type SimulateRequestPayload struct {
	RequestID string            `json:"request_id"`
	Model     string            `json:"model"`
	Prompt    string            `json:"prompt"`
	Headers   map[string]string `json:"headers"`
}

// Server exposes health, verification, and request simulation endpoints for the EPP
// across its configured routing mode (active or pass-through).
type Server struct {
	settings      config.Settings
	picker        *application.EndpointPickerService
	autoscaler    *application.AutoscalerOrchestrator
	grpcReady     atomic.Bool
	leaderElector application.LeaderElector
}

// SetGRPCReady updates the readiness state reported by GET /readyz.
func (s *Server) SetGRPCReady(ready bool) {
	s.grpcReady.Store(ready)
}

// IsGRPCReady reports whether the gRPC ext_proc server is ready to accept connections.
func (s *Server) IsGRPCReady() bool {
	return s.grpcReady.Load()
}

// SetLeaderElector attaches an optional leader elector used to gate autonomous reconciliation.
func (s *Server) SetLeaderElector(elector application.LeaderElector) {
	s.leaderElector = elector
}

// NewServer creates a new EPP verification and simulation Server.
func NewServer(
	settings config.Settings,
	picker *application.EndpointPickerService,
	autoscaler *application.AutoscalerOrchestrator,
) *Server {
	// Cross-wire picker callbacks into the autoscaler so cold-start wakeups and
	// idle/activity tracking stay synchronized during live request handling.
	if picker != nil && autoscaler != nil {
		picker.SetColdStartTrigger(autoscaler.RequestColdStart)
		picker.SetActivityRecorder(autoscaler.RecordRequestActivity)
	}
	return &Server{
		settings:   settings,
		picker:     picker,
		autoscaler: autoscaler,
	}
}

// BuildVerificationReport returns a strictly read-only diagnostic report derived from
// current dependency health and the latest background reconciliation state.
func (s *Server) BuildVerificationReport(ctx context.Context) VerificationReport {
	autoscalerState := s.autoscaler.GetVerificationState(ctx)
	var latest domain.ScalingDecision
	if autoscalerState.LastScalingDecision != nil {
		latest = *autoscalerState.LastScalingDecision
	}

	// Status matrix:
	//   - ok:       OSCAR connected and no reconciliation error
	//   - degraded: either OSCAR disconnected or a reconciliation error occurred
	//   - error:    OSCAR disconnected and a reconciliation error occurred
	status := "ok"
	switch {
	case !autoscalerState.OscarCluster.Connected && autoscalerState.LastError != "":
		status = "error"
	case !autoscalerState.OscarCluster.Connected || autoscalerState.LastError != "":
		status = "degraded"
	}

	return VerificationReport{
		Component:            "oscar-inferencemesh-epp",
		Status:               status,
		Mode:                 s.settings.RoutingMode,
		Config:               s.settings,
		Picker:               s.picker.GetVerificationState(),
		Autoscaler:           autoscalerState,
		LatestReconciliation: latest,
	}
}

// SimulateRequest runs an incoming or synthetic request through the EndpointPickerService
// using its configured routing mode (active or pass-through).
func (s *Server) SimulateRequest(
	ctx context.Context,
	payload SimulateRequestPayload,
) domain.RoutingDecision {
	reqID := payload.RequestID
	if reqID == "" {
		reqID = fmt.Sprintf("sim-%d", time.Now().UnixNano()%1000000)
	}
	model := payload.Model
	if model == "" {
		model = s.settings.ModelName
	}
	prompt := payload.Prompt
	if prompt == "" {
		prompt = "Ping verification prompt"
	}
	if len(prompt) > 80 {
		prompt = prompt[:80]
	}

	reqCtx := domain.InferenceRequestContext{
		RequestID:     reqID,
		Model:         model,
		PromptPreview: prompt,
		Headers:       payload.Headers,
		ReceivedAt:    time.Now().UTC(),
	}
	return s.picker.ProcessRequest(ctx, reqCtx)
}

// Handler returns the http.Handler Multiplexer for the EPP verification server.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	reportedModel := s.settings.ModelName
	if reportedModel == "" {
		reportedModel = "dynamic"
	}

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"}, nil)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "healthy",
			"mode":   s.settings.RoutingMode,
			"model":  reportedModel,
		}, nil)
	})

	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"}, nil)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "alive",
			"mode":   s.settings.RoutingMode,
			"model":  reportedModel,
		}, nil)
	})

	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"}, nil)
			return
		}
		ready := s.grpcReady.Load()
		statusCode := http.StatusOK
		statusText := "ready"
		if !ready {
			statusCode = http.StatusServiceUnavailable
			statusText = "not_ready"
		}
		writeJSON(w, statusCode, map[string]any{
			"status":     statusText,
			"grpc_ready": ready,
			"mode":       s.settings.RoutingMode,
			"model":      reportedModel,
		}, nil)
	})

	mux.HandleFunc("/verify", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"}, nil)
			return
		}
		report := s.BuildVerificationReport(r.Context())
		writeJSON(w, http.StatusOK, report, nil)
	})

	simulateHandler := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"}, nil)
			return
		}
		var payload SimulateRequestPayload
		if r.Body != nil {
			defer r.Body.Close()
			bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
			if len(bodyBytes) > 0 {
				_ = json.Unmarshal(bodyBytes, &payload)
			}
		}

		decision := s.SimulateRequest(r.Context(), payload)
		writeJSON(w, http.StatusOK, decision, decision.ResponseHeaders)
	}

	mux.HandleFunc("/v1/ext_proc/simulate", simulateHandler)
	mux.HandleFunc("/pick", simulateHandler)

	return mux
}

// ListenAndServe starts the autonomous reconciliation loop, HTTP verification server,
// and gRPC ext_proc server with graceful SIGINT/SIGTERM shutdown.
func (s *Server) ListenAndServe() error {
	runCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	controller := application.NewReconciliationController(s.autoscaler, s.settings.ReconcileInterval)
	if s.leaderElector != nil {
		controller.SetLeaderElector(s.leaderElector)
	}
	controller.Start(runCtx)
	defer controller.Stop()

	grpcServer, lis, err := StartGrpcServer(s.settings, s.picker)
	if err != nil {
		return fmt.Errorf("failed to initialize gRPC ext_proc server: %w", err)
	}
	defer func() {
		s.grpcReady.Store(false)
		grpcServer.GracefulStop()
	}()

	errCh := make(chan error, 2)
	s.grpcReady.Store(true)
	go func() {
		err := grpcServer.Serve(lis)
		s.grpcReady.Store(false)
		if err != nil && runCtx.Err() == nil {
			log.Printf("[EPP-gRPC] Server stopped with error: %v", err)
			errCh <- fmt.Errorf("gRPC ext_proc server failed: %w", err)
			return
		}
		if err != nil {
			log.Printf("[EPP-gRPC] Server stopped: %v", err)
		}
	}()

	addr := fmt.Sprintf("%s:%d", s.settings.HTTPHost, s.settings.HTTPPort)
	log.Printf(
		"[EPP-HTTP] Starting Golang verification server on http://%s (GET /livez, GET /readyz, GET /healthz, GET /verify, POST /v1/ext_proc/simulate)",
		addr,
	)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		errCh <- httpServer.ListenAndServe()
	}()

	// Shutdown order: mark gRPC unready first so probes fail immediately, drain HTTP
	// within 5s, then deferred grpcServer.GracefulStop() and controller.Stop() run.
	select {
	case err := <-errCh:
		s.grpcReady.Store(false)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-runCtx.Done():
		s.grpcReady.Store(false)
		log.Printf("[EPP] Shutdown signal received; stopping servers and reconciliation controller...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		return nil
	}
}

// writeJSON marshals payload as indented JSON, applies extraHeaders, and writes the HTTP response.
func writeJSON(
	w http.ResponseWriter,
	status int,
	payload any,
	extraHeaders map[string]string,
) {
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	encoded = append(encoded, '\n')

	w.Header().Set("Content-Type", "application/json")
	for k, v := range extraHeaders {
		w.Header().Set(k, v)
	}
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}
