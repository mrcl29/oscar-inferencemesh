// Package manifests embeds the declarative Kubernetes deployment manifests for OSCAR InferenceMesh.
package manifests

import (
	"embed"
	"fmt"
	"os"
	"regexp"
)

// templateVarPattern matches strict ${KEY} placeholders for template substitution.
var templateVarPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ManifestsFS embeds all declarative YAML manifests bundled in this package.
//
//go:embed *.yaml
var ManifestsFS embed.FS

const (
	// EPPDeploymentFilename is the embedded filename for the EPP Kubernetes deployment.
	EPPDeploymentFilename = "epp-deployment.yaml"
	// EnvoyExtensionPolicyFilename is the embedded filename for the EnvoyExtensionPolicy resource.
	EnvoyExtensionPolicyFilename = "envoy-extension-policy.yaml"
	// EnvoyGatewayFilename is the embedded filename for the EnvoyProxy, GatewayClass, and Gateway resources.
	EnvoyGatewayFilename = "envoy-ai-gateway.yaml"
	// AIGatewayRouteFilename is the embedded filename for InferencePool and AIGatewayRoute.
	AIGatewayRouteFilename = "aigateway-route.yaml"
)

// GetManifest retrieves the manifest by filename. If diskOverridePath is provided and
// exists on the local filesystem, it reads from disk; otherwise, it falls back to the embedded FS.
func GetManifest(filename string, diskOverridePath string) ([]byte, error) {
	if diskOverridePath != "" {
		if data, err := os.ReadFile(diskOverridePath); err == nil {
			return data, nil
		}
	}

	data, err := ManifestsFS.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("embedded manifest '%s' not found: %w", filename, err)
	}
	return data, nil
}

// GetEPPDeploymentManifest returns the EPP deployment manifest, prioritizing disk if present.
func GetEPPDeploymentManifest(diskOverridePath string) ([]byte, error) {
	return GetManifest(EPPDeploymentFilename, diskOverridePath)
}

// GetEnvoyExtensionPolicyManifest returns the EnvoyExtensionPolicy manifest, prioritizing disk if present.
func GetEnvoyExtensionPolicyManifest(diskOverridePath string) ([]byte, error) {
	return GetManifest(EnvoyExtensionPolicyFilename, diskOverridePath)
}

// GetEnvoyGatewayManifest returns the Gateway data-plane manifest, prioritizing disk if present.
func GetEnvoyGatewayManifest(diskOverridePath string) ([]byte, error) {
	return GetManifest(EnvoyGatewayFilename, diskOverridePath)
}

// GetAIGatewayRouteManifest returns the InferencePool and AIGatewayRoute manifest, prioritizing disk if present.
func GetAIGatewayRouteManifest(diskOverridePath string) ([]byte, error) {
	return GetManifest(AIGatewayRouteFilename, diskOverridePath)
}

// RenderManifest substitutes ${VAR} placeholders using only the provided vars map.
// It never reads process environment variables and leaves bare $VAR tokens and unknown
// ${VAR} placeholders untouched.
func RenderManifest(content []byte, vars map[string]string) string {
	return templateVarPattern.ReplaceAllStringFunc(string(content), func(match string) string {
		key := match[2 : len(match)-1]
		if val, exists := vars[key]; exists {
			return val
		}
		return match
	})
}
