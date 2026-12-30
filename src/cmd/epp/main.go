// Command epp is the main entrypoint and composition root for the OSCAR
// InferenceMesh Endpoint Picker (EPP) and OSCAR Elastic Autoscaler.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/application"
	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/extproc"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/k8s"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/metrics"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/oscar"
)

// buildSelector constructs the endpoint selection strategy configured by settings.
func buildSelector(settings config.Settings) domain.EndpointSelectorPort {
	mode := domain.RoutingMode(settings.RoutingMode)
	if mode == domain.RoutingModePassThrough {
		return application.NewPassThroughSelector()
	}
	return application.NewActiveSelectorWithWeights(
		mode,
		settings.MetricsMaxAge,
		application.CompositeWeights{
			KV:      settings.CompositeWeightKV,
			Waiting: settings.CompositeWeightWaiting,
			Running: settings.CompositeWeightRunning,
		},
	)
}

// buildAutoscalerPolicy constructs the autoscaling policy configured by settings.
func buildAutoscalerPolicy(settings config.Settings) domain.AutoscalerPolicyPort {
	if settings.AutoscalerMode == "no_op" {
		return application.NewNoOpAutoscalerPolicy()
	}
	return application.NewActiveAutoscalerPolicy(application.ActiveAutoscalerConfig{
		KVCacheUpscaleThreshold:     settings.KVCacheUpscaleThreshold,
		KVCacheDownscaleThreshold:   settings.KVCacheDownscaleThreshold,
		WaitingQueueUpscaleThresh:   settings.WaitingQueueUpscaleThresh,
		WaitingQueueDownscaleThresh: settings.WaitingQueueDownscaleThresh,
		ScaleUpCooldown:             settings.ScaleUpCooldown,
		ScaleDownCooldown:           settings.ScaleDownCooldown,
		MetricsMaxAge:               settings.MetricsMaxAge,
	})
}

// buildServer wires all infrastructure adapters, application services, and the
// ext_proc/HTTP server, returning a cleanup callback for the metrics collector.
func buildServer(settings config.Settings) (*extproc.Server, *application.EndpointPickerService, *application.AutoscalerOrchestrator, func()) {
	// Keep the local discovery adapter separately because connected-model discovery
	// reads AIGatewayRoute/InferencePool resources from the local cluster even when
	// endpoint discovery itself is federated across multiple clusters.
	localGatewayDiscovery := k8s.NewEndpointDiscoveryAdapter(settings)
	var discovery domain.EndpointDiscoveryPort = localGatewayDiscovery
	if len(settings.FederatedClusters) > 0 {
		discovery = k8s.NewMultiClusterDiscoveryAdapter(settings, settings.FederatedClusters)
	}
	metricsCollector := metrics.NewVllmPrometheusAdapter(settings)
	oscarClient := oscar.NewControlPlaneAdapter(settings)

	selector := buildSelector(settings)
	pickerService := application.NewEndpointPickerServiceWithWaitTimeout(
		discovery,
		metricsCollector,
		selector,
		settings.WorkerWaitTimeout,
	)

	autoscalerPolicy := buildAutoscalerPolicy(settings)
	autoscaler := application.NewAutoscalerOrchestrator(
		settings.ModelName,
		discovery,
		metricsCollector,
		autoscalerPolicy,
		oscarClient,
	)
	// Always source connected models from the local gateway rather than the federated adapter.
	autoscaler.SetConnectedModelDiscovery(localGatewayDiscovery)
	autoscaler.SetWorkloadScaler(k8s.NewKServeWorkloadScaler(settings))

	return extproc.NewServer(settings, pickerService, autoscaler), pickerService, autoscaler, metricsCollector.Close
}

// main parses flags, validates settings, optionally runs a one-shot self-check,
// configures optional in-cluster leader election, and starts the EPP server.
func main() {
	// Runs a one-shot reconciliation, verification report, and simulated routing
	// check using the configured routing mode and autoscaler policy (not only pass-through).
	selfCheck := flag.Bool(
		"self-check",
		false,
		"Run a one-shot pass-through routing and OSCAR autoscaler verification check, print JSON evidence, and exit.",
	)
	portOverride := flag.Int(
		"port",
		0,
		"Override the HTTP verification server port (default: 9091).",
	)
	flag.Parse()

	explicitPort := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			explicitPort = true
		}
	})

	settings := config.FromEnv()
	if explicitPort {
		settings.HTTPPort = *portOverride
	}
	if err := settings.Validate(); err != nil {
		log.Fatalf("[EPP] Invalid configuration: %v", err)
	}

	server, pickerService, autoscaler, cleanup := buildServer(settings)
	defer cleanup()

	if *selfCheck {
		// Diagnostic self-check must never mutate live workloads via cold-start scale-ups.
		pickerService.SetColdStartTrigger(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		_ = autoscaler.ReconcileOnce(ctx)
		report := server.BuildVerificationReport(ctx)
		simModel := settings.ModelName
		if len(report.Autoscaler.ConnectedModels) > 0 {
			simModel = report.Autoscaler.ConnectedModels[0]
		}
		simDecision := server.SimulateRequest(ctx, extproc.SimulateRequestPayload{
			RequestID: "self-check-001",
			Model:     simModel,
			Prompt:    "Verify Golang EPP pass-through pipeline and OSCAR connectivity",
		})
		report.SimulatedRoutingOutcome = &simDecision

		encoded, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			// Explicitly cancel and close resources because log.Fatalf skips deferred calls.
			cancel()
			cleanup()
			log.Fatalf("failed to serialize verification report: %v", err)
		}
		fmt.Println(string(encoded))
		// Explicitly cancel and close resources because os.Exit skips deferred calls.
		cancel()
		cleanup()
		os.Exit(0)
	}

	if settings.LeaderElectionEnabled {
		elector, inCluster, err := k8s.NewInClusterLeaseElector(
			settings.Namespace,
			settings.LeaderElectionLeaseName,
			settings.PodName,
		)
		if err != nil {
			log.Printf("[EPP-Leader] Warning: failed to initialize in-cluster lease elector, running standalone: %v", err)
		} else if inCluster {
			server.SetLeaderElector(elector)
			log.Printf("[EPP-Leader] Enabled Kubernetes Lease leader election (%s/%s, identity=%s)",
				settings.Namespace, settings.LeaderElectionLeaseName, settings.PodName)
		} else {
			log.Printf("[EPP-Leader] Running outside Kubernetes cluster; leader election disabled (standalone mode)")
		}
	}

	if err := server.ListenAndServe(); err != nil {
		// Explicitly run cleanup because log.Fatalf terminates without running defers.
		cleanup()
		log.Fatalf("[EPP] Server exited with error: %v", err)
	}
}
