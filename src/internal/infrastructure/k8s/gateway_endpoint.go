package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// GatewayEndpointInfo describes the resolved callable endpoint for an Envoy AI Gateway.
type GatewayEndpointInfo struct {
	URL                string
	InferenceURL       string
	ServiceNamespace   string
	ServiceName        string
	ServiceType        string
	Port               int
	NodePort           int
	KindHostMapped     bool
	Reachable          bool
	ReachabilityTested bool
	PortForwardHint    string
}

// ResolveGatewayEndpoint discovers the live Envoy proxy Service backing the target Gateway
// and computes the best callable URL (and inference URL) from the current host.
func (d *DefaultKubeDeployer) ResolveGatewayEndpoint(ctx context.Context, opts GatewayDataPlaneOptions) (*GatewayEndpointInfo, error) {
	gwName, gwNS, gwPort, _, _ := normalizeGatewayDataPlaneOpts(opts)

	out, err := d.CommandRunner(ctx, nil, "kubectl", "get", "svc", "-n", "envoy-gateway-system",
		"-l", fmt.Sprintf("gateway.envoyproxy.io/owning-gateway-name=%s", gwName),
		"-o", "json")
	if err != nil {
		return nil, fmt.Errorf("failed to query Envoy proxy Service for gateway %s/%s: %w (%s)", gwNS, gwName, err, strings.TrimSpace(string(out)))
	}

	var svcList struct {
		Items []gatewayServiceItem `json:"items"`
	}
	if err := json.Unmarshal(out, &svcList); err != nil {
		return nil, fmt.Errorf("failed to parse Envoy proxy Service list: %w", err)
	}

	svc, ok := selectGatewayService(svcList.Items, gwNS)
	if !ok {
		return nil, fmt.Errorf("no Envoy proxy Service found in namespace envoy-gateway-system for gateway %s/%s", gwNS, gwName)
	}

	svcNS := svc.Metadata.Namespace
	if svcNS == "" {
		svcNS = "envoy-gateway-system"
	}
	svcName := svc.Metadata.Name

	selectedPort := selectGatewayServicePort(svc.Spec.Ports, gwPort)
	port := int(selectedPort.Port)
	if port <= 0 {
		port = gwPort
	}
	nodePort := int(selectedPort.NodePort)

	svcType := svc.Spec.Type
	if svcType == "" {
		if nodePort > 0 {
			svcType = "NodePort"
		} else {
			svcType = "ClusterIP"
		}
	}

	info := &GatewayEndpointInfo{
		ServiceNamespace: svcNS,
		ServiceName:      svcName,
		ServiceType:      svcType,
		Port:             port,
		NodePort:         nodePort,
		PortForwardHint:  fmt.Sprintf("kubectl -n %s port-forward svc/%s %d:%d", svcNS, svcName, port, port),
	}

	switch svcType {
	case "LoadBalancer":
		addr := firstLoadBalancerAddress(svc)
		if addr == "" {
			addr = d.getGatewayStatusAddress(ctx, gwName, gwNS)
		}
		if addr != "" {
			info.URL = "http://" + net.JoinHostPort(addr, strconv.Itoa(port))
		} else if nodePort > 0 {
			d.populateNodePortURL(ctx, gwName, gwNS, nodePort, info)
		}
	case "NodePort":
		if nodePort > 0 {
			d.populateNodePortURL(ctx, gwName, gwNS, nodePort, info)
		}
	default:
		info.URL = fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", svcName, svcNS, port)
	}

	if info.URL != "" {
		info.InferenceURL = info.URL + "/v1/chat/completions"
		if d.DialTCP != nil && svcType != "ClusterIP" {
			if u, parseErr := url.Parse(info.URL); parseErr == nil && u.Host != "" {
				dialCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				dialErr := d.DialTCP(dialCtx, u.Host)
				cancel()
				info.ReachabilityTested = true
				info.Reachable = dialErr == nil
			}
		}
	}

	return info, nil
}

// selectGatewayServicePort returns the Service port matching gatewayPort, falling back
// to the first declared port or a zero value if ports is empty.
func selectGatewayServicePort(ports []gatewayServicePort, gatewayPort int) gatewayServicePort {
	if len(ports) == 0 {
		return gatewayServicePort{}
	}
	for _, p := range ports {
		if p.Port == int32(gatewayPort) {
			return p
		}
	}
	return ports[0]
}

// firstLoadBalancerAddress returns the first non-empty IP or hostname from a Service's
// LoadBalancer ingress status, or "" if none is assigned yet.
func firstLoadBalancerAddress(svc gatewayServiceItem) string {
	for _, ing := range svc.Status.LoadBalancer.Ingress {
		if ip := strings.TrimSpace(ing.IP); ip != "" {
			return ip
		}
		if host := strings.TrimSpace(ing.Hostname); host != "" {
			return host
		}
	}
	return ""
}

// populateNodePortURL resolves a callable URL for a NodePort Service, preferring a Kind
// Docker host port mapping and falling back to the Gateway status or cluster node address.
func (d *DefaultKubeDeployer) populateNodePortURL(ctx context.Context, gwName, gwNS string, nodePort int, info *GatewayEndpointInfo) {
	if kindCluster := d.detectCurrentKindCluster(ctx); kindCluster != "" {
		if host, hostPort, ok := d.resolveKindHostPortMapping(ctx, kindCluster, nodePort); ok {
			info.URL = "http://" + net.JoinHostPort(host, hostPort)
			info.KindHostMapped = true
			return
		}
	}

	host := d.getGatewayStatusAddress(ctx, gwName, gwNS)
	if host == "" {
		host = d.getClusterNodeAddress(ctx)
	}
	if host != "" {
		info.URL = "http://" + net.JoinHostPort(host, strconv.Itoa(nodePort))
	}
}

// resolveKindHostPortMapping inspects Kind node containers via `docker port` to find the
// host address and port forwarding to nodePort.
func (d *DefaultKubeDeployer) resolveKindHostPortMapping(ctx context.Context, kindCluster string, nodePort int) (host, hostPort string, ok bool) {
	var nodes []string
	if out, err := d.CommandRunner(ctx, nil, "kind", "get", "nodes", "--name", kindCluster); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if n := strings.TrimSpace(line); n != "" {
				nodes = append(nodes, n)
			}
		}
	}
	if len(nodes) == 0 {
		nodes = []string{kindCluster + "-control-plane"}
	}

	portSpec := fmt.Sprintf("%d/tcp", nodePort)
	for _, node := range nodes {
		out, err := d.CommandRunner(ctx, nil, "docker", "port", node, portSpec)
		if err != nil {
			continue
		}
		if h, p, found := parseDockerPortHostAddr(string(out)); found {
			return h, p, true
		}
	}
	return "", "", false
}

// parseDockerPortHostAddr parses `docker port` output, normalizing wildcard binds to
// 127.0.0.1 and preferring IPv4 or hostname entries over IPv6.
func parseDockerPortHostAddr(out string) (host, port string, ok bool) {
	var ipv6Host, ipv6Port string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		h, p, err := net.SplitHostPort(line)
		if err != nil || h == "" || p == "" {
			continue
		}
		if h == "0.0.0.0" || h == "::" {
			h = "127.0.0.1"
		}
		ip := net.ParseIP(h)
		if ip == nil || ip.To4() != nil {
			return h, p, true
		}
		if ipv6Host == "" {
			ipv6Host, ipv6Port = h, p
		}
	}
	if ipv6Host != "" {
		return ipv6Host, ipv6Port, true
	}
	return "", "", false
}

// getGatewayStatusAddress returns the first non-empty address from Gateway.status.addresses.
func (d *DefaultKubeDeployer) getGatewayStatusAddress(ctx context.Context, gwName, gwNS string) string {
	out, err := d.CommandRunner(ctx, nil, "kubectl", "get", "gateway", gwName, "-n", gwNS, "-o", "json")
	if err != nil {
		return ""
	}
	var gw struct {
		Status struct {
			Addresses []struct {
				Value string `json:"value"`
			} `json:"addresses"`
		} `json:"status"`
	}
	if json.Unmarshal(out, &gw) != nil {
		return ""
	}
	for _, a := range gw.Status.Addresses {
		if v := strings.TrimSpace(a.Value); v != "" {
			return v
		}
	}
	return ""
}

// getClusterNodeAddress selects the best reachable node address, preferring a Ready
// node's ExternalIP, then Ready InternalIP, then any ExternalIP, InternalIP, or Hostname.
func (d *DefaultKubeDeployer) getClusterNodeAddress(ctx context.Context) string {
	out, err := d.CommandRunner(ctx, nil, "kubectl", "get", "nodes", "-o", "json")
	if err != nil {
		return ""
	}
	var nodeList struct {
		Items []struct {
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
				Addresses []struct {
					Type    string `json:"type"`
					Address string `json:"address"`
				} `json:"addresses"`
			} `json:"status"`
		} `json:"items"`
	}
	if json.Unmarshal(out, &nodeList) != nil {
		return ""
	}

	var readyInternal, anyExternal, anyInternal, anyHostname string
	for _, n := range nodeList.Items {
		ready := false
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				ready = true
				break
			}
		}
		for _, a := range n.Status.Addresses {
			addr := strings.TrimSpace(a.Address)
			if addr == "" {
				continue
			}
			switch a.Type {
			case "ExternalIP":
				if ready {
					return addr
				}
				if anyExternal == "" {
					anyExternal = addr
				}
			case "InternalIP":
				if ready && readyInternal == "" {
					readyInternal = addr
				}
				if anyInternal == "" {
					anyInternal = addr
				}
			case "Hostname":
				if anyHostname == "" {
					anyHostname = addr
				}
			}
		}
	}
	for _, candidate := range []string{readyInternal, anyExternal, anyInternal, anyHostname} {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}
