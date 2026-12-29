// Command epp is the main entrypoint and composition root for the OSCAR
// InferenceMesh Endpoint Picker (EPP) and OSCAR Elastic Autoscaler skeleton.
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

func buildServer(settings config.Settings) (*extproc.Server, *application.AutoscalerOrchestrator, func()) {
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
	autoscaler.SetConnectedModelDiscovery(localGatewayDiscovery)
	autoscaler.SetWorkloadScaler(k8s.NewKServeWorkloadScaler(settings))

	return extproc.NewServer(settings, pickerService, autoscaler), autoscaler, metricsCollector.Close
}

func main() {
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

	settings := config.FromEnv()
	if *portOverride > 0 {
		settings.HTTPPort = *portOverride
	}
	if err := settings.Validate(); err != nil {
		log.Fatalf("[EPP] Invalid configuration: %v", err)
	}

	server, autoscaler, cleanup := buildServer(settings)
	defer cleanup()

	if *selfCheck {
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
			cancel()
			cleanup()
			log.Fatalf("failed to serialize verification report: %v", err)
		}
		fmt.Println(string(encoded))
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
		cleanup()
		log.Fatalf("[EPP] Server exited with error: %v", err)
	}
}
