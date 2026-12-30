// Package main implements the oscar-im CLI tool for OSCAR InferenceMesh.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/k8s"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/oscar"
)

const (
	// cliVersion is the current release version reported by the oscar-im CLI.
	cliVersion = "0.1.0"
	// banner is the ASCII header printed by top-level CLI commands.
	banner = `
   ____  _____ _____ ___     ____          ________  ___
  / __ \/ ___// ____//   |   / __ \        /  _/   |/  /
 / / / /\__ \/ /    / /| |  / /_/ / _____  / / / /|_/ / 
/ /_/ /___/ / /___ / ___ | / _, _/ /____/ / / / /  / /  
\____//____/\____//_/  |_|/_/ |_|       /___//_/  /_/   
OSCAR-IM v` + cliVersion + "\n"
)

// initOptions captures parsed flags for `oscar-im init` (and forwarded `restart` flags).
type initOptions struct {
	noBuild            bool
	eppImage           string
	skipGateway        bool
	keepGateway        bool
	force              bool
	oscarEndpoint      string
	oscarCluster       string
	modelName          string
	namespace          string
	gatewayName        string
	gatewayPort        int
	gatewayServiceType string
	gatewayNodePort    int
	httpPort           int
	grpcPort           int
	replicas           int
	workerWaitTimeout  int
}

// initFlagDefaults holds fallback flag values loaded from persistent CLI config.
type initFlagDefaults struct {
	oscarEndpoint     string
	oscarCluster      string
	modelName         string
	namespace         string
	httpPort          int
	grpcPort          int
	workerWaitTimeout int
}

// removeOptions captures parsed flags for `oscar-im remove`, including ignored flags forwarded from restart.
type removeOptions struct {
	keepGateway   bool
	skipGateway   bool
	namespace     string
	modelName     string
	gatewayName   string
	force         bool
	oscarEndpoint string
	oscarCluster  string
	httpPort      int
	grpcPort      int
}

// main dispatches top-level oscar-im subcommands to their respective handlers.
func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	command := os.Args[1]
	switch command {
	case "init":
		handleInit(os.Args[2:], false)
	case "model":
		handleModel(os.Args[2:])
	case "status", "info", "check":
		handleStatus(os.Args[2:])
	case "remove":
		handleRemove(os.Args[2:], false)
	case "restart":
		handleRestart(os.Args[2:])
	case "config":
		handleConfig(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("oscar-im CLI version %s\n", cliVersion)
	case "help", "--help", "-h":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", command)
		printUsage()
		os.Exit(1)
	}
}

// printUsage writes the CLI banner, syntax, and available commands to stdout.
func printUsage() {
	fmt.Print(banner)
	fmt.Println("Usage: oscar-im <command> [options]")
	fmt.Println()
	fmt.Println("Available Commands:")
	fmt.Println("  init       Initialize Envoy AI Gateway (controllers + data plane), EPP, and ext_proc filter")
	fmt.Println("  model      Manage models connected to the Envoy Gateway (add, remove, list)")
	fmt.Println("  status     Inspect deployed mesh, connected models, OSCAR/K8s pods, Gateway, and EPP (aliases: info, check)")
	fmt.Println("  remove     Stop and remove deployed components (EPP, EnvoyExtensionPolicy, Gateways)")
	fmt.Println("  restart    Restart the mesh infrastructure (remove followed by init)")
	fmt.Println("  config     View and edit persistent configuration (~/.config/oscar-im/config.yaml)")
	fmt.Println("  version    Display the CLI version")
	fmt.Println("  help       Show help information")
	fmt.Println()
	fmt.Println("Run 'oscar-im <command> --help' for details on specific command options.")
}

// handleStatus parses status flags, inspects cluster/OSCAR/Gateway/EPP health, and renders text or JSON.
func handleStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)

	fileCfg, err := config.LoadOrCreateFileConfig("")
	if err != nil {
		logErr(fmt.Sprintf("failed to load configuration: %v", err))
		os.Exit(1)
	}
	defaultEndpoint := "https://localhost.direct"
	defaultCluster := "local"
	defaultModel := "qwen2-5-05b-instruct"
	defaultNamespace := "oscar-svc"
	defaultHTTPPort := 9091

	if fileCfg != nil {
		if fileCfg.Defaults.Model != "" {
			defaultModel = fileCfg.Defaults.Model
		}
		if fileCfg.Defaults.Namespace != "" {
			defaultNamespace = fileCfg.Defaults.Namespace
		}
		if fileCfg.Defaults.HTTPPort > 0 {
			defaultHTTPPort = fileCfg.Defaults.HTTPPort
		}
		if clusterName, cl, ok := fileCfg.GetActiveCluster(); ok {
			defaultCluster = clusterName
			if cl.Endpoint != "" {
				defaultEndpoint = cl.Endpoint
			}
		}
	}

	opts := k8s.StatusOptions{
		ExtensionPolicyName: "envoy-ai-gateway-epp-ext-proc",
		EPPServiceName:      "oscar-inferencemesh-epp",
	}
	var jsonOut bool
	fs.StringVar(&opts.Namespace, "namespace", envOrDefault("EPP_NAMESPACE", defaultNamespace), "Target Kubernetes namespace")
	fs.StringVar(&opts.ModelName, "model", envOrDefault("EPP_MODEL_NAME", defaultModel), "Target LLM model name")
	fs.StringVar(&opts.GatewayName, "gateway", "envoy-ai-gateway", "Target Envoy Gateway resource name")
	fs.StringVar(&opts.OscarEndpoint, "oscar-endpoint", envOrDefault("OSCAR_ENDPOINT", defaultEndpoint), "OSCAR REST endpoint URL")
	fs.StringVar(&opts.OscarClusterID, "oscar-cluster", envOrDefault("OSCAR_CLUSTER_ID", defaultCluster), "OSCAR cluster ID")
	fs.IntVar(&opts.EPPHTTPPort, "http-port", envIntOrDefault("EPP_HTTP_PORT", defaultHTTPPort), "EPP HTTP verification port")
	fs.IntVar(&opts.GatewayPort, "gateway-port", 8080, "Local Envoy Gateway ingress port")
	fs.BoolVar(&jsonOut, "json", false, "Print full diagnostic report as JSON")
	_ = fs.Parse(args)
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "model" {
			opts.ExplicitModel = true
		}
	})

	settings := buildCLISettings(fileCfg, resolveCLIEndpointArg(fs, opts.OscarEndpoint, opts.OscarClusterID, fileCfg), opts.OscarClusterID, opts.ModelName, opts.Namespace, 8000)
	oscarClient := oscar.NewControlPlaneAdapter(settings)
	discovery := k8s.NewEndpointDiscoveryAdapter(settings)
	inspector := k8s.NewDefaultMeshInspector(oscarClient, discovery)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	report := inspector.Inspect(ctx, opts)
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
		return
	}

	printStatusReport(report)
}

// printStatusReport formats a MeshStatusReport into a human-readable diagnostic summary.
func printStatusReport(r k8s.MeshStatusReport) {
	fmt.Print(banner)
	fmt.Printf("===> Mesh Status Summary (namespace=%s, model=%s)\n\n", r.Namespace, r.ModelName)

	logStep("1. Kubernetes & OSCAR Control Plane")
	if r.KubeConnected {
		fmt.Printf("  - Kubernetes:        Connected (context=%s)\n", r.KubeContext)
	} else {
		fmt.Printf("  - Kubernetes:        UNREACHABLE (%s)\n", r.KubeError)
	}
	if r.Oscar.Connected {
		svcs := "none"
		if len(r.Oscar.RegisteredServices) > 0 {
			svcs = strings.Join(r.Oscar.RegisteredServices, ", ")
		}
		fmt.Printf("  - OSCAR Control:     Connected (cluster=%s, endpoint=%s, services=%d [%s])\n",
			r.Oscar.ClusterID, r.Oscar.Endpoint, len(r.Oscar.RegisteredServices), svcs)
		if r.Oscar.TargetSummary != nil && r.Oscar.TargetSummary.ScaleBoundsConfigured {
			s := r.Oscar.TargetSummary
			activePart := ""
			if s.CurrentMinScale != s.MinReplicas {
				activePart = fmt.Sprintf(", active_min_scale=%d", s.CurrentMinScale)
			}
			fmt.Printf("  - Target in OSCAR:   true (min_scale=%d, max_scale=%d, source=%s%s)\n",
				s.MinReplicas, s.MaxReplicas, s.ScaleSource, activePart)
		} else if r.Oscar.TargetSummary != nil {
			fmt.Printf("  - Target in OSCAR:   true (scale bounds not configured in OSCAR)\n")
		} else {
			fmt.Printf("  - Target in OSCAR:   %v\n", r.Oscar.TargetRegistered)
		}
	} else {
		fmt.Printf("  - OSCAR Control:     Disconnected (%s: %s)\n", r.Oscar.AdapterMode, r.Oscar.Error)
	}

	logStep("2. Model Pods & Endpoint Discovery")
	if r.Workload.LLMServiceExists {
		fmt.Printf("  - LLMInferenceSvc:   Present (desired replicas=%d)\n", r.Workload.DesiredReplicas)
	} else {
		fmt.Printf("  - LLMInferenceSvc:   Not found in namespace '%s'\n", r.Namespace)
	}
	fmt.Printf("  - Worker Pods:       %d Ready / %d Total\n", r.Workload.ReadyWorkerCount, r.Workload.TotalWorkerCount)
	for _, p := range r.Workload.WorkerPods {
		extra := ""
		if p.Issue != "" {
			extra = fmt.Sprintf(" [issue=%s]", p.Issue)
		}
		fmt.Printf("      * %-48s phase=%-11s ready=%s ip=%-13s restarts=%d%s\n",
			p.Name, p.Phase, p.Ready, p.PodIP, p.Restarts, extra)
	}
	if r.Workload.RouterScheduler != nil {
		rs := r.Workload.RouterScheduler
		fmt.Printf("  - Router Scheduler:  %s (phase=%s, ready=%s, ip=%s)\n", rs.Name, rs.Phase, rs.Ready, rs.PodIP)
	}
	fmt.Printf("  - EndpointSlice IPs: %d (%s)\n", len(r.Workload.EndpointSliceIPs), strings.Join(r.Workload.EndpointSliceIPs, ", "))
	fmt.Printf("  - EPP K8s Discovery: %d ready endpoint(s) detected for '%s'\n", len(r.Workload.DiscoveredEndpoints), r.ModelName)
	for _, ep := range r.Workload.DiscoveredEndpoints {
		fmt.Printf("      * %s -> %s:%d\n", ep.Name, ep.Address, ep.Port)
	}

	logStep("3. Envoy Gateway, Routes & ExtensionPolicy")
	fmt.Printf("  - Envoy Controller:  %s\n", r.Gateway.EnvoyControllerStatus)
	fmt.Printf("  - AI GW Controller:  %s\n", r.Gateway.AIGatewayControllerStatus)
	fmt.Printf("  - Data Plane Proxy:  %s\n", emptyFallback(r.Gateway.DataPlaneStatus, "Not provisioned"))
	fmt.Printf("  - Target Gateway:    %s/%s present=%v\n", r.Namespace, r.GatewayName, r.Gateway.TargetGatewayExists)
	if len(r.Gateway.Gateways) > 0 {
		for _, gw := range r.Gateway.Gateways {
			addrPart := ""
			if len(gw.Addresses) > 0 {
				addrPart = fmt.Sprintf(", addresses=[%s]", strings.Join(gw.Addresses, ", "))
			}
			fmt.Printf("      * %s/%s (class=%s, programmed=%s%s)\n", gw.Namespace, gw.Name, gw.ClassName, gw.Programmed, addrPart)
		}
	}
	gwSvcStr := r.Gateway.GatewayService
	if gwSvcStr == "" {
		gwSvcStr = "NONE (no Envoy Gateway proxy Service found)"
	}
	fmt.Printf("  - Gateway Service:   %s\n", gwSvcStr)
	fmt.Printf("  - Localhost Port:    reachable=%v\n", r.Gateway.LocalGatewayPortOpen)
	fmt.Printf("  - AIGatewayRoutes:   %d in namespace '%s'\n", len(r.Gateway.AIGatewayRoutes), r.Namespace)
	for _, rt := range r.Gateway.AIGatewayRoutes {
		fmt.Printf("      * %s/%s (models=[%s], accepted=%s)\n", rt.Namespace, rt.Name, strings.Join(rt.Models, ", "), rt.Accepted)
	}
	ep := r.Gateway.ExtensionPolicy
	if ep.Exists {
		fmt.Printf("  - ExtensionPolicy:   %s -> %s/%s (targetExists=%v, accepted=%s, backend=%s, failOpen=%v)\n",
			ep.Name, ep.TargetKind, ep.TargetName, ep.TargetExists, ep.Accepted, ep.BackendRef, ep.FailOpen)
	} else {
		fmt.Printf("  - ExtensionPolicy:   Not found (%s)\n", ep.Name)
	}

	logStep("4. Connected Models")
	if len(r.ConnectedModels) == 0 {
		fmt.Printf("  - None connected via AIGatewayRoute in namespace '%s'.\n", r.Namespace)
		fmt.Printf("    Run 'oscar-im model add <model-name>' to expose a deployed model.\n")
	} else {
		for _, cm := range r.ConnectedModels {
			eppBadge := ""
			if cm.IsEPPDefaultTarget {
				eppBadge = " [EPP target]"
			}
			fmt.Printf("  - %s%s\n", cm.ModelName, eppBadge)
			fmt.Printf("      Route:       %s (accepted=%s, gateways=[%s])\n",
				cm.RouteName, emptyFallback(cm.RouteAccepted, "Unknown"), strings.Join(cm.GatewayRefs, ", "))
			fmt.Printf("      Backend:     %s\n", emptyFallback(cm.BackendTarget, "unresolved"))
			fmt.Printf("      OSCAR / K8s: oscarRegistered=%v, desiredReplicas=%d, workers=%d/%d Ready, endpointsDetected=%d\n",
				cm.RegisteredInOSCAR, cm.DesiredReplicas, cm.ReadyWorkers, cm.TotalWorkers, len(cm.DiscoveredEndpoints))
			for _, p := range cm.WorkerPods {
				fmt.Printf("        * pod=%-46s phase=%-10s ready=%s ip=%s\n", p.Name, p.Phase, p.Ready, p.PodIP)
			}
		}
	}
	if len(r.UnconnectedModels) > 0 {
		fmt.Printf("  - Unconnected OSCAR/KServe Models: %s\n", strings.Join(r.UnconnectedModels, ", "))
		fmt.Printf("    Hint: Run 'oscar-im model add <model-name>' to connect them to the Gateway.\n")
	}

	logStep("5. Endpoint Picker (EPP)")
	fmt.Printf("  - Deployment:        %s (pod=%s, phase=%s, ip=%s)\n",
		r.EPP.DeploymentStatus, r.EPP.PodName, r.EPP.PodPhase, r.EPP.PodIP)
	if r.EPP.VerifyReachable && r.EPP.Verify != nil {
		v := r.EPP.Verify
		fmt.Printf("  - /verify Source:    %s\n", r.EPP.VerifySource)
		fmt.Printf("  - Routing Mode:      %s (status=%s)\n", v.Mode, v.Status)
		fmt.Printf("  - Processed Reqs:    %d (recent decisions buffered=%d)\n",
			v.Picker.TotalRequestsProcessed, v.Picker.RecentDecisionsBuffered)
		fmt.Printf("  - EPP->OSCAR State:  connected=%v (mode=%s)\n",
			v.Autoscaler.OscarCluster.Connected, v.Autoscaler.OscarCluster.AdapterMode)
		if v.Autoscaler.DynamicModelDiscovery {
			monitored := "none (waiting for oscar-im model add)"
			if len(v.Autoscaler.ConnectedModels) > 0 {
				monitored = strings.Join(v.Autoscaler.ConnectedModels, ", ")
			}
			fmt.Printf("  - Monitored Models:  %s\n", monitored)
			if len(v.Autoscaler.Models) > 1 {
				for _, ms := range v.Autoscaler.Models {
					boundsStr := "unconfigured"
					if ms.OscarScaleBounds != nil && ms.OscarScaleBounds.Configured {
						boundsStr = fmt.Sprintf("min=%d, max=%d", ms.OscarScaleBounds.MinReplicas, ms.OscarScaleBounds.MaxReplicas)
					}
					reason := "pending"
					if ms.LastScalingDecision != nil && ms.LastScalingDecision.Reason != "" {
						reason = ms.LastScalingDecision.Reason
					} else if ms.LastError != "" {
						reason = ms.LastError
					}
					fmt.Printf("      * %-28s [%s] %s\n", ms.ServiceName, boundsStr, reason)
				}
			}
		}
		if v.Autoscaler.OscarScaleBounds != nil && v.Autoscaler.OscarScaleBounds.Configured {
			fmt.Printf("  - OSCAR ScaleBounds: min=%d, max=%d\n",
				v.Autoscaler.OscarScaleBounds.MinReplicas, v.Autoscaler.OscarScaleBounds.MaxReplicas)
		}
		fmt.Printf("  - Autoscaler Obs:    %s\n", v.Autoscaler.LastScalingDecision.Reason)
	} else {
		fmt.Printf("  - /verify State:     Unreachable (%s)\n", r.EPP.VerifyError)
	}

	logStep("6. Diagnostic Findings")
	for _, f := range r.Findings {
		switch f.Severity {
		case k8s.SeverityOK:
			fmt.Printf("  \033[0;32m[OK]\033[0m   [%s] %s\n", f.Component, f.Message)
		case k8s.SeverityWarn:
			fmt.Printf("  \033[1;33m[WARN]\033[0m [%s] %s\n", f.Component, f.Message)
		case k8s.SeverityFail:
			fmt.Printf("  \033[0;31m[FAIL]\033[0m [%s] %s\n", f.Component, f.Message)
		}
		if f.Hint != "" {
			fmt.Printf("         Hint: %s\n", f.Hint)
		}
	}
	fmt.Println()
}

// handleConfig delegates `oscar-im config` subcommands to the config package CLI handler.
func handleConfig(args []string) {
	if err := config.RunConfigCommand(args, os.Stdin, os.Stdout); err != nil {
		logErr(err.Error())
		os.Exit(1)
	}
}

// registerInitFlags binds `oscar-im init` flags to opts using environment and file-config defaults.
func registerInitFlags(fs *flag.FlagSet, opts *initOptions, d initFlagDefaults) {
	fs.BoolVar(&opts.noBuild, "no-build", false, "Skip local Docker image build and deploy using an existing EPP image")
	fs.StringVar(&opts.eppImage, "epp-image", envOrDefault("EPP_IMAGE", "oscar-inferencemesh-epp:latest"), "Container image for the EPP Kubernetes Deployment")
	fs.BoolVar(&opts.skipGateway, "skip-gateway", false, "Skip Envoy AI Gateway deployment check (default: false)")
	fs.BoolVar(&opts.keepGateway, "keep-gateway", false, "Alias for --skip-gateway (keep Envoy Gateway intact)")
	fs.BoolVar(&opts.force, "force", false, "Force rebuild and redeployment even if components are already running and available")
	fs.StringVar(&opts.oscarEndpoint, "oscar-endpoint", envOrDefault("OSCAR_ENDPOINT", d.oscarEndpoint), "OSCAR REST endpoint URL")
	fs.StringVar(&opts.oscarCluster, "oscar-cluster", envOrDefault("OSCAR_CLUSTER_ID", d.oscarCluster), "OSCAR cluster ID in configuration")
	fs.StringVar(&opts.modelName, "model", envOrDefault("EPP_MODEL_NAME", d.modelName), "Target LLM model name registered in OSCAR")
	fs.StringVar(&opts.namespace, "namespace", envOrDefault("EPP_NAMESPACE", d.namespace), "Target Kubernetes namespace")
	fs.StringVar(&opts.gatewayName, "gateway", "envoy-ai-gateway", "Envoy Gateway resource name")
	fs.IntVar(&opts.gatewayPort, "gateway-port", 8080, "Envoy Gateway HTTP ingress port")
	fs.StringVar(&opts.gatewayServiceType, "gateway-service-type", envOrDefault("GATEWAY_SERVICE_TYPE", "NodePort"), "Envoy proxy Service type (NodePort, LoadBalancer, or ClusterIP)")
	fs.IntVar(&opts.gatewayNodePort, "gateway-node-port", envIntOrDefault("GATEWAY_NODE_PORT", 0), "Optional fixed NodePort (30000-32767) when --gateway-service-type=NodePort (0 = Kubernetes auto-assign)")
	fs.IntVar(&opts.httpPort, "http-port", envIntOrDefault("EPP_HTTP_PORT", d.httpPort), "EPP HTTP verification server port")
	fs.IntVar(&opts.grpcPort, "grpc-port", envIntOrDefault("EPP_GRPC_PORT", d.grpcPort), "EPP gRPC ext_proc server port")
	fs.IntVar(&opts.replicas, "replicas", envIntOrDefault("EPP_REPLICAS", 1), "Number of EPP replicas (>= 2 enables PodDisruptionBudget and HA Lease failover)")
	fs.IntVar(&opts.workerWaitTimeout, "worker-wait-timeout", envIntOrDefault("EPP_WORKER_WAIT_TIMEOUT_SEC", d.workerWaitTimeout), "Maximum seconds to wait for a ready worker (default: 30)")
}

// handleInit validates prerequisites, deploys Envoy AI Gateway (unless skipped),
// builds/loads and deploys the EPP, and summarizes the resolved gateway endpoint.
func handleInit(args []string, isRestart bool) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)

	fileCfg, err := config.LoadOrCreateFileConfig("")
	if err != nil {
		logErr(fmt.Sprintf("failed to load configuration: %v", err))
		os.Exit(1)
	}
	defaults := initFlagDefaults{
		oscarEndpoint:     "https://localhost.direct",
		oscarCluster:      "local",
		modelName:         "qwen2-5-05b-instruct",
		namespace:         "oscar-svc",
		httpPort:          9091,
		grpcPort:          9002,
		workerWaitTimeout: 30,
	}

	if fileCfg != nil {
		if fileCfg.Defaults.Model != "" {
			defaults.modelName = fileCfg.Defaults.Model
		}
		if fileCfg.Defaults.Namespace != "" {
			defaults.namespace = fileCfg.Defaults.Namespace
		}
		if fileCfg.Defaults.HTTPPort > 0 {
			defaults.httpPort = fileCfg.Defaults.HTTPPort
		}
		if fileCfg.Defaults.GRPCPort > 0 {
			defaults.grpcPort = fileCfg.Defaults.GRPCPort
		}
		if fileCfg.Defaults.WorkerWaitTimeout > 0 {
			defaults.workerWaitTimeout = fileCfg.Defaults.WorkerWaitTimeout
		}
		if clusterName, cl, ok := fileCfg.GetActiveCluster(); ok {
			defaults.oscarCluster = clusterName
			if cl.Endpoint != "" {
				defaults.oscarEndpoint = cl.Endpoint
			}
		}
	}

	opts := initOptions{}
	registerInitFlags(fs, &opts, defaults)

	_ = fs.Parse(args)
	if opts.workerWaitTimeout <= 0 {
		logErr("--worker-wait-timeout must be greater than zero")
		os.Exit(1)
	}
	if opts.replicas < 1 {
		logErr("--replicas must be greater than or equal to 1")
		os.Exit(1)
	}
	if err := k8s.ValidateGatewayDataPlaneOptions(k8s.GatewayDataPlaneOptions{
		GatewayName:        opts.gatewayName,
		GatewayNamespace:   opts.namespace,
		GatewayPort:        opts.gatewayPort,
		GatewayServiceType: opts.gatewayServiceType,
		GatewayNodePort:    opts.gatewayNodePort,
	}); err != nil {
		logErr(err.Error())
		os.Exit(1)
	}
	effectiveSettings := buildCLISettings(fileCfg, resolveCLIEndpointArg(fs, opts.oscarEndpoint, opts.oscarCluster, fileCfg), opts.oscarCluster, opts.modelName, opts.namespace, 0)
	opts.oscarEndpoint = effectiveSettings.OscarEndpoint
	effectiveSettings.HTTPPort = opts.httpPort
	effectiveSettings.GRPCExtProcPort = opts.grpcPort
	effectiveSettings.WorkerWaitTimeout = time.Duration(opts.workerWaitTimeout) * time.Second
	if err := effectiveSettings.Validate(); err != nil {
		logErr(fmt.Sprintf("invalid configuration: %v", err))
		os.Exit(1)
	}
	if fileCfg != nil {
		if err := persistInitDefaults(fileCfg, opts.workerWaitTimeout, opts.httpPort, opts.grpcPort); err != nil {
			logErr(fmt.Sprintf("failed to persist CLI defaults: %v", err))
			os.Exit(1)
		}
	}
	if opts.keepGateway {
		opts.skipGateway = true
	}

	if !isRestart {
		fmt.Print(banner)
	}
	buildMode := "local docker build"
	if opts.noBuild {
		buildMode = "skipped (--no-build)"
	}
	fmt.Println("===> Initializing OSCAR-IM...")
	fmt.Printf("  - EPP Deployment:     Kubernetes Pod (image: %s, build: %s)\n", opts.eppImage, buildMode)
	fmt.Printf("  - Model Target:       %s\n", opts.modelName)
	fmt.Printf("  - Namespace:          %s\n", opts.namespace)
	fmt.Printf("  - OSCAR Endpoint:     %s (Cluster: %s)\n", opts.oscarEndpoint, opts.oscarCluster)
	fmt.Printf("  - ExtProc gRPC Port:  %d\n", opts.grpcPort)
	fmt.Printf("  - Worker Wait Timeout: %d seconds\n", opts.workerWaitTimeout)
	fmt.Printf("  - HTTP Verify Port:   %d\n", opts.httpPort)
	fmt.Println()

	repoRoot := findRepoRoot()
	deployer := k8s.NewDefaultKubeDeployer()

	// 1. Pre-flight check: Kubernetes cluster connectivity with auto-retry
	logStep("1. Verifying Kubernetes Cluster connectivity")
	k8sChecker := k8s.NewDefaultClusterChecker()
	k8sCtx, cancelK8s := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancelK8s()

	k8sStatus := k8sChecker.CheckReadiness(k8sCtx, 15, 2*time.Second, func(attempt, max int, wait time.Duration) {
		logWarn(fmt.Sprintf("Kubernetes API server not responding yet (attempt %d/%d). Waiting %v...", attempt, max, wait))
	})
	if !k8sStatus.Ready {
		logErr(k8sStatus.Error.Error())
		os.Exit(1)
	}
	logInfo(fmt.Sprintf("Connected to Kubernetes: %s", k8sStatus.EndpointInfo))

	// 2. Validate OSCAR connectivity
	logStep("2. Validating OSCAR Control Plane connectivity")
	oscarClient := oscar.NewControlPlaneAdapter(effectiveSettings)
	oscarCtx, cancelOscar := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelOscar()

	clusterInfo := oscarClient.GetClusterInfo(oscarCtx)
	if clusterInfo.Connected {
		logInfo(fmt.Sprintf("Connected to OSCAR cluster '%s' at %s", opts.oscarCluster, opts.oscarEndpoint))
		svcSummary, _ := oscarClient.GetService(oscarCtx, opts.modelName)
		if svcSummary != nil {
			if svcSummary.ScaleBoundsConfigured {
				logInfo(fmt.Sprintf("Found registered service '%s' in OSCAR (min_scale=%d, max_scale=%d, source=%s).",
					opts.modelName, svcSummary.MinReplicas, svcSummary.MaxReplicas, svcSummary.ScaleSource))
			} else {
				logInfo(fmt.Sprintf("Found registered service '%s' in OSCAR (scale bounds not configured in OSCAR).", opts.modelName))
			}
		} else {
			logWarn(fmt.Sprintf("Service '%s' is not yet registered in OSCAR (can be registered later).", opts.modelName))
		}
	} else {
		logWarn(fmt.Sprintf("OSCAR check note: %s (proceeding with gateway deployment...)", clusterInfo.Error))
	}

	deployCtx, cancelDeploy := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancelDeploy()

	// 3. Deploy/Verify Envoy AI Gateway (controllers + data plane)
	if !opts.skipGateway {
		logStep("3. Ensuring Envoy Gateway & Envoy AI Gateway are deployed")
		gatewayScript := filepath.Join(repoRoot, "scripts", "production", "deploy-gateway.sh")
		if fileExists(gatewayScript) {
			env := map[string]string{
				"FORCE": strconv.FormatBool(opts.force),
			}
			if err := runScriptWithEnv(gatewayScript, env); err != nil {
				logErr(fmt.Sprintf("Failed to deploy Envoy AI Gateway: %v", err))
				os.Exit(1)
			}
		} else {
			logInfo("Running in standalone binary mode (using embedded deployment orchestrator)...")
			if err := deployer.DeployGateway(deployCtx, opts.force); err != nil {
				logErr(fmt.Sprintf("Failed to deploy Envoy AI Gateway: %v", err))
				os.Exit(1)
			}
			logInfo("Envoy Gateway & Envoy AI Gateway controllers are deployed and Available.")
		}

		gwLogExtra := ""
		if opts.gatewayServiceType == "NodePort" {
			if opts.gatewayNodePort > 0 {
				gwLogExtra = fmt.Sprintf(", nodePort=%d", opts.gatewayNodePort)
			} else {
				gwLogExtra = ", nodePort=auto"
			}
		}
		logInfo(fmt.Sprintf("Provisioning Envoy Gateway data plane '%s/%s' (port=%d, type=%s%s)...",
			opts.namespace, opts.gatewayName, opts.gatewayPort, opts.gatewayServiceType, gwLogExtra))
		gwOpts := k8s.GatewayDataPlaneOptions{
			GatewayName:        opts.gatewayName,
			GatewayNamespace:   opts.namespace,
			GatewayPort:        opts.gatewayPort,
			GatewayServiceType: opts.gatewayServiceType,
			GatewayNodePort:    opts.gatewayNodePort,
			Force:              opts.force,
		}
		if err := deployer.DeployGatewayDataPlane(deployCtx, gwOpts); err != nil {
			logErr(fmt.Sprintf("Failed to provision Envoy Gateway data plane: %v", err))
			os.Exit(1)
		}
		logInfo("Envoy Gateway data plane is Available and listening.")
	} else {
		logInfo("Skipping Gateway deployment as requested (--skip-gateway).")
	}

	// 4. Deploy EPP as a Kubernetes Pod & Service
	logStep("4. Deploying EPP as a Kubernetes Pod")
	metricsTimeoutSec := strconv.FormatFloat(effectiveSettings.MetricsScrapeTimeout.Seconds(), 'f', -1, 64)
	metricsMaxAgeSec := strconv.FormatFloat(effectiveSettings.MetricsMaxAge.Seconds(), 'f', -1, 64)
	weightKV := strconv.FormatFloat(effectiveSettings.CompositeWeightKV, 'f', -1, 64)
	weightWaiting := strconv.FormatFloat(effectiveSettings.CompositeWeightWaiting, 'f', -1, 64)
	weightRunning := strconv.FormatFloat(effectiveSettings.CompositeWeightRunning, 'f', -1, 64)
	kvCacheThreshold := strconv.FormatFloat(effectiveSettings.KVCacheUpscaleThreshold, 'f', -1, 64)
	kvCacheDownThreshold := strconv.FormatFloat(effectiveSettings.KVCacheDownscaleThreshold, 'f', -1, 64)
	queueThreshold := strconv.Itoa(effectiveSettings.WaitingQueueUpscaleThresh)
	queueDownThreshold := strconv.Itoa(effectiveSettings.WaitingQueueDownscaleThresh)
	scaleUpCooldownSec := strconv.Itoa(int(effectiveSettings.ScaleUpCooldown.Seconds()))
	scaleDownCooldownSec := strconv.Itoa(int(effectiveSettings.ScaleDownCooldown.Seconds()))
	reconcileIntervalSec := strconv.Itoa(int(effectiveSettings.ReconcileInterval.Seconds()))
	oscarVerifySSL := strconv.FormatBool(effectiveSettings.OscarVerifySSL)
	inClusterOscarEndpoint := config.NormalizeInClusterOscarEndpoint(opts.oscarEndpoint)

	if !opts.noBuild {
		dockerfilePath := filepath.Join(repoRoot, "deploy", "Dockerfile.epp")
		if repoRoot == "" || !fileExists(dockerfilePath) {
			logErr("Local Dockerfile (deploy/Dockerfile.epp) not found; run from the repo or pass --no-build --epp-image <registry>/oscar-inferencemesh-epp:<version>")
			os.Exit(1)
		}
		logInfo(fmt.Sprintf("Building EPP image '%s' from %s...", opts.eppImage, dockerfilePath))
		kindCluster, err := deployer.BuildAndLoadEPPImage(deployCtx, opts.eppImage, repoRoot)
		if err != nil {
			logErr(fmt.Sprintf("Failed to build/load EPP image: %v", err))
			os.Exit(1)
		}
		if kindCluster != "" {
			logInfo(fmt.Sprintf("Loaded '%s' into active Kind cluster '%s'.", opts.eppImage, kindCluster))
		} else if isUnpinnedOrLocalImage(opts.eppImage) {
			logWarn(fmt.Sprintf("Targeting a non-Kind cluster with image '%s'; push a versioned tag to a reachable registry and use --no-build --epp-image <registry>/oscar-inferencemesh-epp:<version>.", opts.eppImage))
		}
	}

	authUser := effectiveSettings.OscarAuthUser
	authPassword := effectiveSettings.OscarAuthPassword
	authToken := effectiveSettings.OscarAuthToken
	if authUser == "" && authPassword == "" && authToken == "" {
		detectedUser, detectedPass := detectInClusterOscarAuth(deployCtx)
		if detectedUser != "" || detectedPass != "" {
			authUser, authPassword = detectedUser, detectedPass
			logInfo("Detected OSCAR credentials from deployment/oscar in namespace 'oscar'.")
		}
	}

	eppOpts := k8s.EPPDeployOptions{
		Namespace:            opts.namespace,
		ModelName:            opts.modelName,
		EPPImage:             opts.eppImage,
		HTTPPort:             opts.httpPort,
		GRPCPort:             opts.grpcPort,
		Replicas:             opts.replicas,
		LeaderElection:       strconv.FormatBool(effectiveSettings.LeaderElectionEnabled),
		FederatedClusters:    effectiveSettings.FederatedClusters,
		OscarEndpoint:        inClusterOscarEndpoint,
		OscarClusterID:       opts.oscarCluster,
		OscarVerifySSL:       oscarVerifySSL,
		OscarAuthUser:        authUser,
		OscarAuthPassword:    authPassword,
		OscarAuthToken:       authToken,
		RoutingMode:          effectiveSettings.RoutingMode,
		WeightKV:             weightKV,
		WeightWaiting:        weightWaiting,
		WeightRunning:        weightRunning,
		MetricsTimeoutSec:    metricsTimeoutSec,
		MetricsMaxAgeSec:     metricsMaxAgeSec,
		AutoscalerMode:       effectiveSettings.AutoscalerMode,
		KVCacheThreshold:     kvCacheThreshold,
		KVCacheDownThreshold: kvCacheDownThreshold,
		QueueThreshold:       queueThreshold,
		QueueDownThreshold:   queueDownThreshold,
		ScaleUpCooldownSec:   scaleUpCooldownSec,
		ScaleDownCooldownSec: scaleDownCooldownSec,
		ReconcileIntervalSec: reconcileIntervalSec,
		WorkerWaitTimeout:    strconv.Itoa(opts.workerWaitTimeout),
		Force:                opts.force,
	}
	if err := deployer.DeployEPP(deployCtx, eppOpts); err != nil {
		logErr(fmt.Sprintf("Failed to deploy EPP pod: %v", err))
		os.Exit(1)
	}
	logInfo(fmt.Sprintf("EPP is successfully deployed and running in namespace '%s' (replicas=%d, http=%d, grpc=%d).",
		opts.namespace, opts.replicas, opts.httpPort, opts.grpcPort))

	// 5. Remove legacy gateway-wide EnvoyExtensionPolicy if present; InferencePool routes attach endpointPickerRef natively.
	logStep("5. Verifying ext_proc Attachment Strategy (InferencePool Native)")
	_ = deployer.RemoveExtensionPolicy(deployCtx, k8s.ExtensionPolicyOptions{
		Namespace:           opts.namespace,
		ExtensionPolicyName: "envoy-ai-gateway-epp-ext-proc",
	})
	logInfo("EndpointPicker gRPC will be bound per model via InferencePool endpointPickerRef (TLS on port " + strconv.Itoa(opts.grpcPort) + ").")

	gwEndpoint, gwEpErr := deployer.ResolveGatewayEndpoint(deployCtx, k8s.GatewayDataPlaneOptions{
		GatewayName:      opts.gatewayName,
		GatewayNamespace: opts.namespace,
		GatewayPort:      opts.gatewayPort,
	})

	logStep("Initialization Completed Successfully")
	fmt.Println("Summary:")
	fmt.Printf("  ✓ Envoy AI Gateway (%s/%s:%d) is ready\n", opts.namespace, opts.gatewayName, opts.gatewayPort)
	for _, line := range formatGatewayEndpointSummaryLines(gwEndpoint, gwEpErr) {
		fmt.Println(line)
	}
	fmt.Printf("  ✓ InferencePool EndpointPicker gRPC TLS on port %d is ready\n", opts.grpcPort)
	fmt.Printf("  ✓ EPP is deployed as a Kubernetes Pod & Service in namespace '%s'\n", opts.namespace)
	fmt.Printf("  → Next: deploy a model in OSCAR and connect its route manually:\n")
	fmt.Printf("      oscar-im model add %s --namespace %s\n\n", opts.modelName, opts.namespace)
}

// formatGatewayEndpointSummaryLines formats the resolved Envoy Gateway URL and optional port-forward hints.
func formatGatewayEndpointSummaryLines(ep *k8s.GatewayEndpointInfo, resolveErr error) []string {
	if resolveErr != nil {
		return []string{fmt.Sprintf("  ! Gateway Endpoint:  could not be resolved automatically (%v)", resolveErr)}
	}
	if ep == nil {
		return nil
	}
	var lines []string
	if ep.URL != "" {
		var details string
		switch ep.ServiceType {
		case "NodePort":
			details = fmt.Sprintf("Service: %s/%s, NodePort %d->%d", ep.ServiceNamespace, ep.ServiceName, ep.Port, ep.NodePort)
			if ep.KindHostMapped {
				details += ", Kind host mapping"
			}
		case "LoadBalancer":
			details = fmt.Sprintf("Service: %s/%s, LoadBalancer", ep.ServiceNamespace, ep.ServiceName)
		default:
			details = fmt.Sprintf("Service: %s/%s, %s — in-cluster only", ep.ServiceNamespace, ep.ServiceName, ep.ServiceType)
		}
		lines = append(lines,
			fmt.Sprintf("  ✓ Gateway Endpoint:  %s  (%s)", ep.URL, details),
			fmt.Sprintf("  → Inference URL:     %s", ep.InferenceURL),
		)
		if ((ep.ReachabilityTested && !ep.Reachable) || ep.ServiceType == "ClusterIP") && ep.PortForwardHint != "" {
			lines = append(lines,
				"  ! Direct access from this host may require port-forwarding:",
				fmt.Sprintf("      %s", ep.PortForwardHint),
			)
		}
		return lines
	}
	lines = append(lines,
		fmt.Sprintf("  ! Gateway Endpoint:  pending external address (Service: %s/%s, %s)", ep.ServiceNamespace, ep.ServiceName, ep.ServiceType),
	)
	if ep.PortForwardHint != "" {
		lines = append(lines, fmt.Sprintf("      %s", ep.PortForwardHint))
	}
	return lines
}

// resolveModelTestInferenceURL returns the gateway inference URL for curl examples,
// falling back to localhost:<fallbackPort> when resolution produced no URL.
func resolveModelTestInferenceURL(ep *k8s.GatewayEndpointInfo, fallbackPort int) string {
	if ep != nil && ep.InferenceURL != "" {
		return ep.InferenceURL
	}
	if fallbackPort <= 0 {
		fallbackPort = 8080
	}
	return fmt.Sprintf("http://localhost:%d/v1/chat/completions", fallbackPort)
}

// persistInitDefaults validates and saves worker wait timeout and EPP ports to the persistent config file.
func persistInitDefaults(fileCfg *config.FileConfig, workerWaitSec, httpPort, grpcPort int) error {
	if workerWaitSec <= 0 {
		return fmt.Errorf("worker wait timeout must be greater than zero")
	}
	if httpPort < 1 || httpPort > 65535 {
		return fmt.Errorf("http port must be in 1..65535")
	}
	if grpcPort < 1 || grpcPort > 65535 {
		return fmt.Errorf("grpc port must be in 1..65535")
	}
	fileCfg.Defaults.WorkerWaitTimeout = workerWaitSec
	fileCfg.Defaults.HTTPPort = httpPort
	fileCfg.Defaults.GRPCPort = grpcPort
	return config.SaveFileConfig("", fileCfg)
}

// isUnpinnedOrLocalImage reports whether image is empty, uses the mutable :latest tag,
// or lacks a registry/repository slash prefix.
func isUnpinnedOrLocalImage(image string) bool {
	trimmed := strings.TrimSpace(image)
	if trimmed == "" || strings.HasSuffix(trimmed, ":latest") {
		return true
	}
	return !strings.Contains(trimmed, "/")
}

// detectInClusterOscarAuth reads OSCAR_USERNAME and OSCAR_PASSWORD env values from deployment/oscar
// in the oscar namespace when no explicit credentials are configured locally.
func detectInClusterOscarAuth(ctx context.Context) (string, string) {
	readEnv := func(name string) string {
		cmd := exec.CommandContext(ctx, "kubectl", "-n", "oscar", "get", "deployment", "oscar",
			"-o", fmt.Sprintf("jsonpath={.spec.template.spec.containers[0].env[?(@.name==\"%s\")].value}", name))
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	return readEnv("OSCAR_USERNAME"), readEnv("OSCAR_PASSWORD")
}

// persistWorkerWaitTimeout validates and stores the default worker wait timeout in the config file.
func persistWorkerWaitTimeout(fileCfg *config.FileConfig, seconds int) error {
	if seconds <= 0 {
		return fmt.Errorf("worker wait timeout must be greater than zero")
	}
	fileCfg.Defaults.WorkerWaitTimeout = seconds
	return config.SaveFileConfig("", fileCfg)
}

// handleRestart runs remove followed by init with the same CLI arguments.
func handleRestart(args []string) {
	fmt.Print(banner)
	fmt.Println("===> Restarting OSCAR-IM (remove + init)...")
	fmt.Println()

	handleRemove(args, true)
	handleInit(args, true)
}

// handleRemove tears down ExtensionPolicy, EPP resources, and optionally model routes and Gateways.
func handleRemove(args []string, isRestart bool) {
	fs := flag.NewFlagSet("remove", flag.ExitOnError)

	fileCfg, err := config.LoadOrCreateFileConfig("")
	if err != nil {
		logErr(fmt.Sprintf("failed to load configuration: %v", err))
		os.Exit(1)
	}
	defaultNamespace := "oscar-svc"
	defaultModel := "qwen2-5-05b-instruct"

	if fileCfg != nil {
		if fileCfg.Defaults.Namespace != "" {
			defaultNamespace = fileCfg.Defaults.Namespace
		}
		if fileCfg.Defaults.Model != "" {
			defaultModel = fileCfg.Defaults.Model
		}
	}

	opts := removeOptions{}
	fs.BoolVar(&opts.keepGateway, "keep-gateway", false, "Keep Envoy Gateway and Envoy AI Gateway intact; only remove EPP and ExtensionPolicy")
	fs.BoolVar(&opts.skipGateway, "skip-gateway", false, "Alias for --keep-gateway")
	fs.StringVar(&opts.namespace, "namespace", envOrDefault("EPP_NAMESPACE", defaultNamespace), "Target Kubernetes namespace")
	fs.StringVar(&opts.modelName, "model", envOrDefault("EPP_MODEL_NAME", defaultModel), "Target LLM model name")
	fs.StringVar(&opts.gatewayName, "gateway", "envoy-ai-gateway", "Envoy Gateway resource name")

	// Passthrough flags from init / restart
	fs.Bool("no-build", false, "Ignored by remove (passed to init during restart)")
	fs.String("epp-image", "", "Ignored by remove (passed to init during restart)")
	fs.BoolVar(&opts.force, "force", false, "Ignored by remove (passed to init during restart)")
	fs.StringVar(&opts.oscarEndpoint, "oscar-endpoint", "", "Ignored by remove")
	fs.StringVar(&opts.oscarCluster, "oscar-cluster", "", "Ignored by remove")
	fs.IntVar(&opts.httpPort, "http-port", 9091, "Ignored by remove")
	fs.IntVar(&opts.grpcPort, "grpc-port", 9002, "Ignored by remove")
	fs.Int("replicas", 1, "Ignored by remove (passed to init during restart)")
	fs.Int("worker-wait-timeout", 30, "Ignored by remove (passed to init during restart)")
	fs.Int("gateway-port", 8080, "Ignored by remove")
	fs.String("gateway-service-type", "NodePort", "Ignored by remove")
	fs.Int("gateway-node-port", 0, "Ignored by remove (passed to init during restart)")

	_ = fs.Parse(args)
	if opts.skipGateway {
		opts.keepGateway = true
	}

	if !isRestart {
		fmt.Print(banner)
	}
	fmt.Println("===> Removing OSCAR-IM...")
	fmt.Printf("  - Namespace:    %s\n", opts.namespace)
	fmt.Printf("  - Keep Gateway: %v\n", opts.keepGateway)
	fmt.Println()

	repoRoot := findRepoRoot()
	deployer := k8s.NewDefaultKubeDeployer()

	// 1. Pre-flight check: Kubernetes cluster connectivity with auto-retry
	logStep("1. Verifying Kubernetes Cluster connectivity")
	k8sChecker := k8s.NewDefaultClusterChecker()
	k8sCtx, cancelK8s := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelK8s()

	k8sStatus := k8sChecker.CheckReadiness(k8sCtx, 5, 2*time.Second, func(attempt, max int, wait time.Duration) {
		logWarn(fmt.Sprintf("Kubernetes API server not responding yet (attempt %d/%d). Waiting %v...", attempt, max, wait))
	})
	if !k8sStatus.Ready {
		logErr(k8sStatus.Error.Error())
		os.Exit(1)
	}
	logInfo(fmt.Sprintf("Connected to Kubernetes: %s", k8sStatus.EndpointInfo))

	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancelCleanup()

	// 2. Remove EnvoyExtensionPolicy (ext_proc gRPC filter)
	logStep("2. Removing EnvoyExtensionPolicy (ext_proc gRPC filter)")
	extPolicyScript := filepath.Join(repoRoot, "scripts", "production", "deploy-extension-policy.sh")
	if fileExists(extPolicyScript) {
		policyEnv := map[string]string{
			"NAMESPACE": opts.namespace,
		}
		if err := runScriptWithEnv(extPolicyScript, policyEnv, "--delete"); err != nil {
			logWarn(fmt.Sprintf("Note during EnvoyExtensionPolicy script removal: %v", err))
		}
	} else {
		logInfo("Running in standalone binary mode (removing EnvoyExtensionPolicy)...")
		policyOpts := k8s.ExtensionPolicyOptions{
			Namespace:           opts.namespace,
			ExtensionPolicyName: "envoy-ai-gateway-epp-ext-proc",
		}
		if err := deployer.RemoveExtensionPolicy(cleanupCtx, policyOpts); err != nil {
			logWarn(fmt.Sprintf("Note during EnvoyExtensionPolicy removal: %v", err))
		}
	}
	logInfo("EnvoyExtensionPolicy removed.")

	// 3. Remove EPP Deployment & Service
	logStep("3. Removing EPP (Deployment, Service, RBAC)")
	deployEppScript := filepath.Join(repoRoot, "scripts", "production", "deploy-epp.sh")
	if fileExists(deployEppScript) {
		env := map[string]string{
			"NAMESPACE": opts.namespace,
		}
		if err := runScriptWithEnv(deployEppScript, env, "--delete"); err != nil {
			logWarn(fmt.Sprintf("Note during EPP script removal: %v", err))
		}
	} else {
		logInfo("Running in standalone binary mode (removing EPP resources)...")
		eppOpts := k8s.EPPDeployOptions{
			Namespace: opts.namespace,
		}
		if err := deployer.RemoveEPP(cleanupCtx, eppOpts); err != nil {
			logWarn(fmt.Sprintf("Note during EPP removal: %v", err))
		}
	}
	logInfo("EPP resources removed.")

	// 4. Remove Gateways (if !keepGateway)
	if !opts.keepGateway {
		logStep("4. Removing model routes, Gateway data plane & Envoy controllers")
		_ = exec.CommandContext(cleanupCtx, "kubectl", "delete",
			"aigatewayroute,inferencepool,aiservicebackend,backend", "-n", opts.namespace,
			"-l", "app.kubernetes.io/part-of=oscar-inferencemesh", "--ignore-not-found=true").Run()
		if err := deployer.RemoveGatewayDataPlane(cleanupCtx, k8s.GatewayDataPlaneOptions{
			GatewayName:      opts.gatewayName,
			GatewayNamespace: opts.namespace,
		}); err != nil {
			logWarn(fmt.Sprintf("Note during Gateway data plane removal: %v", err))
		}

		gatewayScript := filepath.Join(repoRoot, "scripts", "production", "deploy-gateway.sh")
		if fileExists(gatewayScript) {
			if err := runScriptWithEnv(gatewayScript, nil, "--uninstall"); err != nil {
				logWarn(fmt.Sprintf("Note during Gateway script uninstallation: %v", err))
			}
		} else {
			logInfo("Running in standalone binary mode (uninstalling Envoy Gateways)...")
			if err := deployer.RemoveGateway(cleanupCtx); err != nil {
				logWarn(fmt.Sprintf("Note during Gateway removal: %v", err))
			}
		}
		logInfo("Envoy Gateway and Envoy AI Gateway uninstalled.")
	} else {
		logInfo("Keeping Envoy Gateway and Envoy AI Gateway intact (--keep-gateway).")
	}

	logStep("Removal Completed Successfully")
	fmt.Println("Summary:")
	fmt.Printf("  ✓ EnvoyExtensionPolicy removed\n")
	fmt.Printf("  ✓ EPP resources removed from namespace '%s'\n", opts.namespace)
	if !opts.keepGateway {
		fmt.Printf("  ✓ Envoy AI Gateway and Envoy Gateway uninstalled\n\n")
	} else {
		fmt.Printf("  ✓ Envoy Gateway retained\n\n")
	}
}

// runScript executes a bash helper script with the inherited process environment.
func runScript(scriptPath string) error {
	return runScriptWithEnv(scriptPath, nil)
}

// runScriptWithEnv executes a bash helper script with extra environment variables and CLI arguments.
func runScriptWithEnv(scriptPath string, extraEnv map[string]string, extraArgs ...string) error {
	cmdArgs := append([]string{"bash", scriptPath}, extraArgs...)
	cmd := exec.Command("/usr/bin/env", cmdArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	for k, v := range extraEnv {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}
	return cmd.Run()
}

// fileExists reports whether path exists and refers to a regular file (not a directory).
func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// findRepoRoot walks upward from the current working directory looking for src/go.mod.
// Returns an empty string when invoked outside the repository checkout.
func findRepoRoot() string {
	// Start from current directory and walk upwards
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "src", "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// envOrDefault returns the environment variable value for key, or fallback if unset or empty.
func envOrDefault(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}

// envIntOrDefault parses the trimmed environment variable key as an integer,
// returning fallback if unset, empty, or invalid.
func envIntOrDefault(key string, fallback int) int {
	val := strings.TrimSpace(os.Getenv(key))
	if val == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(val)
	if err != nil {
		return fallback
	}
	return parsed
}

// logInfo writes a green [INFO] line to stdout.
func logInfo(msg string) {
	fmt.Printf("\033[0;32m[INFO]\033[0m %s\n", msg)
}

// logWarn writes a yellow [WARN] line to stdout.
func logWarn(msg string) {
	fmt.Printf("\033[1;33m[WARN]\033[0m %s\n", msg)
}

// logErr writes a red [ERROR] line to stdout.
func logErr(msg string) {
	fmt.Printf("\033[0;31m[ERROR]\033[0m %s\n", msg)
}

// logStep writes a bold cyan step header to stdout.
func logStep(msg string) {
	fmt.Printf("\n\033[0;36m\033[1m===> %s\033[0m\n", msg)
}

// emptyFallback returns fallback when val is empty or whitespace-only.
func emptyFallback(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

// handleModel dispatches `oscar-im model` subcommands (add, remove, list).
func handleModel(args []string) {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		printModelUsage()
		return
	}

	sub := args[0]
	rest := args[1:]
	switch sub {
	case "add", "connect":
		handleModelConnect(rest)
	case "remove", "disconnect", "rm":
		handleModelDisconnect(rest)
	case "list", "ls":
		handleModelList(rest)
	default:
		logErr(fmt.Sprintf("Unknown model subcommand: %s", sub))
		printModelUsage()
		os.Exit(1)
	}
}

// printModelUsage writes usage instructions for `oscar-im model` subcommands.
func printModelUsage() {
	fmt.Println("Usage: oscar-im model <subcommand> [model-name] [options]")
	fmt.Println()
	fmt.Println("Subcommands:")
	fmt.Println("  add      Connect an existing OSCAR/KServe model to the Envoy Gateway (alias: connect)")
	fmt.Println("  remove   Disconnect a model's Envoy Gateway route and backends (aliases: disconnect, rm)")
	fmt.Println("  list     List connected models and unconnected OSCAR/KServe models (alias: ls)")
}

// resolveCLIEndpointArg returns an empty endpoint when switching to a non-active cluster
// without an explicit --oscar-endpoint flag or OSCAR_ENDPOINT environment variable, so
// buildCLISettings adopts the target cluster's stored endpoint instead of the active default.
func resolveCLIEndpointArg(fs *flag.FlagSet, flagEndpoint, clusterID string, fileCfg *config.FileConfig) string {
	explicit := false
	if fs != nil {
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "oscar-endpoint" {
				explicit = true
			}
		})
	}
	if explicit || os.Getenv("OSCAR_ENDPOINT") != "" {
		return flagEndpoint
	}
	if fileCfg != nil && clusterID != "" {
		activeName, _, _ := fileCfg.GetActiveCluster()
		if clusterID != activeName {
			return ""
		}
	}
	return flagEndpoint
}

// buildCLISettings starts from config.FromEnv and applies explicit CLI overrides,
// loading endpoint/auth/TLS from the selected cluster profile when oscarClusterID differs from the active cluster.
func buildCLISettings(
	fileCfg *config.FileConfig,
	oscarEndpoint string,
	oscarClusterID string,
	modelName string,
	namespace string,
	defaultBackendPort int,
) config.Settings {
	settings := config.FromEnv()
	if fileCfg != nil && oscarClusterID != "" {
		activeName, _, _ := fileCfg.GetActiveCluster()
		if oscarClusterID != activeName {
			if cl, ok := fileCfg.Clusters[oscarClusterID]; ok {
				if oscarEndpoint == "" && os.Getenv("OSCAR_ENDPOINT") == "" && cl.Endpoint != "" {
					settings.OscarEndpoint = cl.Endpoint
				}
				if os.Getenv("OSCAR_VERIFY_SSL") == "" {
					settings.OscarVerifySSL = cl.SSLVerify
				}
				if os.Getenv("OSCAR_AUTH_USER") == "" {
					settings.OscarAuthUser = cl.AuthUser
				}
				if os.Getenv("OSCAR_AUTH_PASSWORD") == "" {
					settings.OscarAuthPassword = cl.AuthPassword
				}
				if os.Getenv("OSCAR_AUTH_TOKEN") == "" {
					settings.OscarAuthToken = cl.AuthToken
				}
			}
		}
	}
	if oscarEndpoint != "" {
		settings.OscarEndpoint = oscarEndpoint
	}
	if oscarClusterID != "" {
		settings.OscarClusterID = oscarClusterID
	}
	if modelName != "" {
		settings.ModelName = modelName
	}
	if namespace != "" {
		settings.Namespace = namespace
	}
	if defaultBackendPort > 0 {
		settings.DefaultBackendPort = defaultBackendPort
	}
	return settings
}

// loadModelDefaults returns default namespace, model, OSCAR endpoint, cluster ID, and loaded file config.
func loadModelDefaults() (namespace, model, endpoint, cluster string, fileCfg *config.FileConfig, err error) {
	namespace = "oscar-svc"
	model = "qwen2-5-05b-instruct"
	endpoint = "https://localhost.direct"
	cluster = "local"
	fileCfg, err = config.LoadOrCreateFileConfig("")
	if err != nil {
		return namespace, model, endpoint, cluster, nil, err
	}
	if fileCfg != nil {
		if fileCfg.Defaults.Namespace != "" {
			namespace = fileCfg.Defaults.Namespace
		}
		if fileCfg.Defaults.Model != "" {
			model = fileCfg.Defaults.Model
		}
		if clName, cl, ok := fileCfg.GetActiveCluster(); ok {
			cluster = clName
			if cl.Endpoint != "" {
				endpoint = cl.Endpoint
			}
		}
	}
	return namespace, model, endpoint, cluster, fileCfg, nil
}

// reorderFlagArgs separates flags (and their values) from positional arguments so Go's
// flag package accepts options placed after the positional model name, honoring "--"
// and consulting fs to avoid consuming positional arguments after bool flags.
func reorderFlagArgs(fs *flag.FlagSet, args []string) ([]string, []string) {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			flags = append(flags, arg)
			if !strings.Contains(arg, "=") {
				name := strings.TrimLeft(arg, "-")
				isBool := false
				if fs != nil {
					if f := fs.Lookup(name); f != nil {
						if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
							isBool = true
						}
					}
				} else if arg == "--force" || arg == "-force" || arg == "--help" || arg == "-h" {
					isBool = true
				}
				if !isBool && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					flags = append(flags, args[i+1])
					i++
				}
			}
		} else {
			positional = append(positional, arg)
		}
	}
	return flags, positional
}

// handleModelConnect connects an existing OSCAR/KServe model to Envoy Gateway via InferencePool routes
// and removes any legacy gateway-wide EnvoyExtensionPolicy.
func handleModelConnect(args []string) {
	defaultNS, defaultModel, defaultEndpoint, defaultCluster, fileCfg, err := loadModelDefaults()
	if err != nil {
		logErr(fmt.Sprintf("failed to load configuration: %v", err))
		os.Exit(1)
	}
	fs := flag.NewFlagSet("model add", flag.ExitOnError)
	defaultGRPCPort := 9002
	if fileCfg != nil && fileCfg.Defaults.GRPCPort > 0 {
		defaultGRPCPort = fileCfg.Defaults.GRPCPort
	}
	opts := k8s.ModelRouteOptions{}
	var oscarEndpoint, oscarCluster string
	fs.StringVar(&opts.Namespace, "namespace", envOrDefault("EPP_NAMESPACE", defaultNS), "Target Kubernetes namespace")
	fs.StringVar(&opts.ModelName, "model", "", "Model name registered in OSCAR/KServe")
	fs.StringVar(&opts.GatewayName, "gateway", "envoy-ai-gateway", "Target Envoy Gateway name")
	fs.StringVar(&opts.GatewayNamespace, "gateway-namespace", "", "Target Envoy Gateway namespace (defaults to --namespace)")
	fs.StringVar(&opts.TargetBackendHost, "backend-host", "", "Override backend service FQDN")
	fs.IntVar(&opts.TargetBackendPort, "backend-port", 8000, "Backend service HTTP port")
	fs.IntVar(&opts.EPPGRPCPort, "grpc-port", envIntOrDefault("EPP_GRPC_PORT", defaultGRPCPort), "EPP gRPC ext_proc port referenced by InferencePool")
	fs.StringVar(&oscarEndpoint, "oscar-endpoint", envOrDefault("OSCAR_ENDPOINT", defaultEndpoint), "OSCAR REST endpoint")
	fs.StringVar(&oscarCluster, "oscar-cluster", envOrDefault("OSCAR_CLUSTER_ID", defaultCluster), "OSCAR cluster ID")
	fs.BoolVar(&opts.Force, "force", false, "Force reapply route manifests")

	flagArgs, posArgs := reorderFlagArgs(fs, args)
	_ = fs.Parse(flagArgs)
	if len(posArgs) == 0 {
		posArgs = fs.Args()
	}
	if opts.ModelName == "" && len(posArgs) > 0 {
		opts.ModelName = posArgs[0]
	}
	if opts.ModelName == "" {
		opts.ModelName = defaultModel
		logInfo(fmt.Sprintf("Using default model '%s'.", opts.ModelName))
	}
	if opts.GatewayNamespace == "" {
		opts.GatewayNamespace = opts.Namespace
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	logStep(fmt.Sprintf("Connecting model '%s' to Gateway '%s/%s'", opts.ModelName, opts.GatewayNamespace, opts.GatewayName))

	settings := buildCLISettings(fileCfg, resolveCLIEndpointArg(fs, oscarEndpoint, oscarCluster, fileCfg), oscarCluster, opts.ModelName, opts.Namespace, opts.TargetBackendPort)
	oscarClient := oscar.NewControlPlaneAdapter(settings)
	if info := oscarClient.GetClusterInfo(ctx); info.Connected {
		if svc, _ := oscarClient.GetService(ctx, opts.ModelName); svc != nil {
			if svc.ScaleBoundsConfigured {
				logInfo(fmt.Sprintf("OSCAR service '%s' verified in cluster '%s' (min_scale=%d, max_scale=%d).",
					opts.ModelName, oscarCluster, svc.MinReplicas, svc.MaxReplicas))
			} else {
				logInfo(fmt.Sprintf("OSCAR service '%s' verified in cluster '%s'.", opts.ModelName, oscarCluster))
			}
		} else {
			logWarn(fmt.Sprintf("Service '%s' not found in OSCAR cluster '%s'; continuing with Kubernetes route.", opts.ModelName, oscarCluster))
		}
	}

	endpoints, err := k8s.NewEndpointDiscoveryAdapter(settings).ListEndpoints(ctx, opts.ModelName)
	if err != nil {
		logWarn(fmt.Sprintf("Could not check worker pods yet: %v", err))
	} else {
		logInfo(fmt.Sprintf("Detected %d ready worker endpoint(s) for '%s'.", len(endpoints), opts.ModelName))
	}

	deployer := k8s.NewDefaultKubeDeployer()
	if err := deployer.ConnectModelRoute(ctx, opts); err != nil {
		logErr(err.Error())
		os.Exit(1)
	}
	// Remove legacy gateway-wide EnvoyExtensionPolicy if present so InferencePool endpointPickerRef owns ext_proc cleanly without duplicate plaintext calls.
	_ = deployer.RemoveExtensionPolicy(ctx, k8s.ExtensionPolicyOptions{
		Namespace:           opts.Namespace,
		ExtensionPolicyName: "envoy-ai-gateway-epp-ext-proc",
	})

	gwEndpoint, _ := deployer.ResolveGatewayEndpoint(ctx, k8s.GatewayDataPlaneOptions{
		GatewayName:      opts.GatewayName,
		GatewayNamespace: opts.GatewayNamespace,
	})
	testURL := resolveModelTestInferenceURL(gwEndpoint, 8080)

	logInfo(fmt.Sprintf("Model '%s' connected to Envoy Gateway.", opts.ModelName))
	fmt.Printf("  Test with:\n    curl -i -X POST %s -H 'Content-Type: application/json' -H 'x-ai-eg-model: %s' -d '{\"model\":\"%s\",\"messages\":[{\"role\":\"user\",\"content\":\"Hola\"}],\"max_tokens\":30}'\n", testURL, opts.ModelName, opts.ModelName)
	if gwEndpoint != nil && ((gwEndpoint.ReachabilityTested && !gwEndpoint.Reachable) || gwEndpoint.ServiceType == "ClusterIP") && gwEndpoint.PortForwardHint != "" {
		fmt.Printf("  (Direct access from this host may require: %s)\n", gwEndpoint.PortForwardHint)
	}
	fmt.Println()
}

// handleModelDisconnect removes a model's Envoy Gateway route and backend resources.
func handleModelDisconnect(args []string) {
	defaultNS, defaultModel, _, _, _, err := loadModelDefaults()
	if err != nil {
		logErr(fmt.Sprintf("failed to load configuration: %v", err))
		os.Exit(1)
	}
	fs := flag.NewFlagSet("model remove", flag.ExitOnError)
	opts := k8s.ModelRouteOptions{}
	fs.StringVar(&opts.Namespace, "namespace", envOrDefault("EPP_NAMESPACE", defaultNS), "Target Kubernetes namespace")
	fs.StringVar(&opts.ModelName, "model", "", "Model name to disconnect")

	flagArgs, posArgs := reorderFlagArgs(fs, args)
	_ = fs.Parse(flagArgs)
	if len(posArgs) == 0 {
		posArgs = fs.Args()
	}
	if opts.ModelName == "" && len(posArgs) > 0 {
		opts.ModelName = posArgs[0]
	}
	if opts.ModelName == "" {
		opts.ModelName = defaultModel
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	logStep(fmt.Sprintf("Disconnecting model '%s' from Envoy Gateway (%s)", opts.ModelName, opts.Namespace))
	if err := k8s.NewDefaultKubeDeployer().DisconnectModelRoute(ctx, opts); err != nil {
		logErr(err.Error())
		os.Exit(1)
	}
	logInfo(fmt.Sprintf("Disconnected route and backends for model '%s'.", opts.ModelName))
}

// handleModelList inspects and prints connected models alongside unconnected OSCAR/KServe models.
func handleModelList(args []string) {
	defaultNS, defaultModel, defaultEndpoint, defaultCluster, fileCfg, err := loadModelDefaults()
	if err != nil {
		logErr(fmt.Sprintf("failed to load configuration: %v", err))
		os.Exit(1)
	}
	defaultHTTPPort := 9091
	if fileCfg != nil && fileCfg.Defaults.HTTPPort > 0 {
		defaultHTTPPort = fileCfg.Defaults.HTTPPort
	}
	fs := flag.NewFlagSet("model list", flag.ExitOnError)
	opts := k8s.StatusOptions{
		GatewayName:         "envoy-ai-gateway",
		ExtensionPolicyName: "envoy-ai-gateway-epp-ext-proc",
		EPPServiceName:      "oscar-inferencemesh-epp",
		EPPHTTPPort:         envIntOrDefault("EPP_HTTP_PORT", defaultHTTPPort),
		GatewayPort:         8080,
	}
	fs.StringVar(&opts.Namespace, "namespace", envOrDefault("EPP_NAMESPACE", defaultNS), "Target Kubernetes namespace")
	fs.StringVar(&opts.ModelName, "model", envOrDefault("EPP_MODEL_NAME", defaultModel), "Default model filter")
	fs.StringVar(&opts.OscarEndpoint, "oscar-endpoint", envOrDefault("OSCAR_ENDPOINT", defaultEndpoint), "OSCAR REST endpoint")
	fs.StringVar(&opts.OscarClusterID, "oscar-cluster", envOrDefault("OSCAR_CLUSTER_ID", defaultCluster), "OSCAR cluster ID")
	_ = fs.Parse(args)

	settings := buildCLISettings(fileCfg, resolveCLIEndpointArg(fs, opts.OscarEndpoint, opts.OscarClusterID, fileCfg), opts.OscarClusterID, opts.ModelName, opts.Namespace, 8000)
	inspector := k8s.NewDefaultMeshInspector(oscar.NewControlPlaneAdapter(settings), k8s.NewEndpointDiscoveryAdapter(settings))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	report := inspector.Inspect(ctx, opts)
	logStep(fmt.Sprintf("Connected Models (namespace=%s)", opts.Namespace))
	if len(report.ConnectedModels) == 0 {
		fmt.Println("  (none connected via AIGatewayRoute)")
	}
	for _, cm := range report.ConnectedModels {
		fmt.Printf("  - %-25s route=%s accepted=%s workers=%d/%d endpoints=%d backend=%s\n",
			cm.ModelName, cm.RouteName, emptyFallback(cm.RouteAccepted, "Unknown"),
			cm.ReadyWorkers, cm.TotalWorkers, len(cm.DiscoveredEndpoints), cm.BackendTarget)
	}
	if len(report.UnconnectedModels) > 0 {
		fmt.Printf("\nUnconnected OSCAR/KServe models: %s\n", strings.Join(report.UnconnectedModels, ", "))
		fmt.Printf("Connect with: oscar-im model add <model-name> --namespace %s\n", opts.Namespace)
	}
}
