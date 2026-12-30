package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// defaultLeaseDuration is the TTL written to Lease.spec.leaseDurationSeconds when unset.
	defaultLeaseDuration = 15 * time.Second
	// defaultRenewInterval is how often the active leader renews its Lease.
	defaultRenewInterval = 5 * time.Second
	// defaultRetryInterval is how often standby replicas poll to acquire or observe the Lease.
	defaultRetryInterval = 2 * time.Second
	// rfc3339MicroFormat formats timestamps with exact 6-digit microsecond precision,
	// matching Kubernetes coordination.k8s.io/v1 metav1.MicroTime serialization.
	rfc3339MicroFormat = "2006-01-02T15:04:05.000000Z"
)

// LeaseElectorConfig configures a zero-client-go Kubernetes coordination.k8s.io/v1 Lease elector.
type LeaseElectorConfig struct {
	Namespace     string
	LeaseName     string
	Identity      string
	APIServer     string
	Token         string
	TokenProvider func() (string, error)
	HTTPClient    *http.Client
	LeaseDuration time.Duration
	RenewInterval time.Duration
	RetryInterval time.Duration
	Now           func() time.Time
}

// k8sLease models a coordination.k8s.io/v1 Lease resource exchanged with the API server.
type k8sLease struct {
	APIVersion string       `json:"apiVersion"`
	Kind       string       `json:"kind"`
	Metadata   k8sLeaseMeta `json:"metadata"`
	Spec       k8sLeaseSpec `json:"spec"`
}

// k8sLeaseMeta models Lease object metadata including resourceVersion for optimistic locking.
type k8sLeaseMeta struct {
	Name            string `json:"name"`
	Namespace       string `json:"namespace"`
	ResourceVersion string `json:"resourceVersion,omitempty"`
}

// k8sLeaseSpec models the holder and timing fields of a Kubernetes Lease.
type k8sLeaseSpec struct {
	HolderIdentity       string `json:"holderIdentity,omitempty"`
	LeaseDurationSeconds int32  `json:"leaseDurationSeconds,omitempty"`
	AcquireTime          string `json:"acquireTime,omitempty"`
	RenewTime            string `json:"renewTime,omitempty"`
	LeaseTransitions     int32  `json:"leaseTransitions,omitempty"`
}

// K8sLeaseElector implements active-passive leader election backed by a Kubernetes Lease object.
type K8sLeaseElector struct {
	cfg           LeaseElectorConfig
	leaseURL      string
	collectionURL string
	isLeader      atomic.Bool

	mu             sync.RWMutex
	holderIdentity string
	lastRenewedAt  time.Time
}

// NewK8sLeaseElector validates cfg and builds a K8sLeaseElector.
func NewK8sLeaseElector(cfg LeaseElectorConfig) (*K8sLeaseElector, error) {
	cfg.Namespace = strings.TrimSpace(cfg.Namespace)
	cfg.LeaseName = strings.TrimSpace(cfg.LeaseName)
	cfg.Identity = strings.TrimSpace(cfg.Identity)
	cfg.APIServer = strings.TrimRight(strings.TrimSpace(cfg.APIServer), "/")
	if cfg.Namespace == "" || cfg.LeaseName == "" {
		return nil, fmt.Errorf("lease namespace and name must not be empty")
	}
	if cfg.Identity == "" {
		return nil, fmt.Errorf("lease identity must not be empty")
	}
	if cfg.APIServer == "" {
		return nil, fmt.Errorf("lease api server must not be empty")
	}
	if cfg.LeaseDuration <= 0 {
		cfg.LeaseDuration = defaultLeaseDuration
	}
	if cfg.RenewInterval <= 0 {
		cfg.RenewInterval = defaultRenewInterval
	}
	if cfg.RetryInterval <= 0 {
		cfg.RetryInterval = defaultRetryInterval
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	collectionURL := fmt.Sprintf("%s/apis/coordination.k8s.io/v1/namespaces/%s/leases", cfg.APIServer, url.PathEscape(cfg.Namespace))
	return &K8sLeaseElector{
		cfg:           cfg,
		collectionURL: collectionURL,
		leaseURL:      collectionURL + "/" + url.PathEscape(cfg.LeaseName),
	}, nil
}

// NewInClusterLeaseElector constructs a Lease elector using the pod's mounted service-account
// credentials. When not running inside a Kubernetes cluster, it returns (nil, false, nil).
func NewInClusterLeaseElector(namespace, leaseName, identity string) (*K8sLeaseElector, bool, error) {
	if _, err := os.ReadFile(serviceAccountTokenPath); err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read service-account token for leader election: %w", err)
	}
	host := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST"))
	port := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_PORT"))
	if host == "" {
		return nil, false, nil
	}
	if port == "" {
		port = "443"
	}
	caBytes, err := os.ReadFile(serviceAccountCAPath)
	if err != nil {
		return nil, false, fmt.Errorf("read service-account CA for leader election: %w", err)
	}
	tlsCfg, err := buildInClusterTLSConfig(caBytes)
	if err != nil {
		return nil, false, err
	}
	apiServer := fmt.Sprintf("https://%s:%s", host, port)
	// Bracket bare IPv6 literals so the resulting HTTPS URL is valid.
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		apiServer = fmt.Sprintf("https://[%s]:%s", host, port)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	elector, err := NewK8sLeaseElector(LeaseElectorConfig{
		Namespace: namespace,
		LeaseName: leaseName,
		Identity:  identity,
		APIServer: apiServer,
		TokenProvider: func() (string, error) {
			b, err := os.ReadFile(serviceAccountTokenPath)
			if err != nil {
				return "", err
			}
			return strings.TrimSpace(string(b)), nil
		},
		HTTPClient: &http.Client{
			Transport: tr,
			Timeout:   5 * time.Second,
		},
	})
	if err != nil {
		return nil, false, err
	}
	return elector, true, nil
}

// IsLeader reports whether this instance currently holds the Kubernetes Lease.
func (e *K8sLeaseElector) IsLeader() bool {
	return e.isLeader.Load()
}

// Identity reports this instance's holder identity.
func (e *K8sLeaseElector) Identity() string {
	return e.cfg.Identity
}

// HolderIdentity returns the most recently observed Lease holder identity.
func (e *K8sLeaseElector) HolderIdentity() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.holderIdentity
}

// setLeadership updates the local leadership flag, observed holder, and renewal timestamp,
// logging transitions only when leadership state actually changes.
func (e *K8sLeaseElector) setLeadership(leader bool, holder string, renewedAt time.Time) {
	prev := e.isLeader.Swap(leader)
	e.mu.Lock()
	e.holderIdentity = holder
	if leader && !renewedAt.IsZero() {
		e.lastRenewedAt = renewedAt
	} else if !leader {
		e.lastRenewedAt = time.Time{}
	}
	e.mu.Unlock()
	if leader && !prev {
		log.Printf("[EPP-Leader] Acquired lease %s/%s as %s", e.cfg.Namespace, e.cfg.LeaseName, e.cfg.Identity)
	} else if !leader && prev {
		log.Printf("[EPP-Leader] Released/lost lease %s/%s (holder=%q)", e.cfg.Namespace, e.cfg.LeaseName, holder)
	}
}

// Run loops acquiring and renewing the Lease until ctx is cancelled, then releases it best-effort.
func (e *K8sLeaseElector) Run(ctx context.Context) {
	defer func() {
		if e.IsLeader() {
			releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			e.releaseBestEffort(releaseCtx)
		}
	}()

	for {
		if ctx.Err() != nil {
			return
		}
		if err := e.tryAcquireOrRenew(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[EPP-Leader] Lease cycle error for %s/%s: %v", e.cfg.Namespace, e.cfg.LeaseName, err)
			e.mu.RLock()
			last := e.lastRenewedAt
			e.mu.RUnlock()
			// Local expiration safety net: step down if renewal errors persist past
			// LeaseDuration so a partitioned former leader stops reconciling autonomously.
			if e.IsLeader() && !last.IsZero() && e.cfg.Now().Sub(last) >= e.cfg.LeaseDuration {
				e.setLeadership(false, "", time.Time{})
			}
		}

		wait := e.cfg.RetryInterval
		if e.IsLeader() {
			wait = e.cfg.RenewInterval
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// tryAcquireOrRenew performs one leader-election cycle: creating a missing Lease,
// renewing a Lease held by this identity, observing an active foreign holder, or
// attempting optimistic takeover of an empty or expired Lease.
func (e *K8sLeaseElector) tryAcquireOrRenew(ctx context.Context) error {
	now := e.cfg.Now().UTC()
	nowStr := now.Format(rfc3339MicroFormat)
	leaseSec := int32(e.cfg.LeaseDuration.Seconds())
	if leaseSec < 1 {
		leaseSec = 1
	}

	lease, status, err := e.getLease(ctx)
	if err != nil {
		return err
	}

	if status == http.StatusNotFound {
		newLease := k8sLease{
			APIVersion: "coordination.k8s.io/v1",
			Kind:       "Lease",
			Metadata: k8sLeaseMeta{
				Name:      e.cfg.LeaseName,
				Namespace: e.cfg.Namespace,
			},
			Spec: k8sLeaseSpec{
				HolderIdentity:       e.cfg.Identity,
				LeaseDurationSeconds: leaseSec,
				AcquireTime:          nowStr,
				RenewTime:            nowStr,
			},
		}
		code, err := e.writeLease(ctx, http.MethodPost, e.collectionURL, newLease)
		if err != nil {
			// 409 Conflict indicates another replica won the optimistic race; step down cleanly.
			if code == http.StatusConflict {
				e.setLeadership(false, "", time.Time{})
				return nil
			}
			return err
		}
		e.setLeadership(true, e.cfg.Identity, now)
		return nil
	}

	holder := lease.Spec.HolderIdentity
	if holder == e.cfg.Identity {
		lease.APIVersion = "coordination.k8s.io/v1"
		lease.Kind = "Lease"
		lease.Spec.LeaseDurationSeconds = leaseSec
		lease.Spec.RenewTime = nowStr
		if lease.Spec.AcquireTime == "" {
			lease.Spec.AcquireTime = nowStr
		}
		code, err := e.writeLease(ctx, http.MethodPut, e.leaseURL, *lease)
		if err != nil {
			// 409 Conflict means resourceVersion moved externally; cede leadership and retry next tick.
			if code == http.StatusConflict {
				e.setLeadership(false, "", time.Time{})
				return nil
			}
			return err
		}
		e.setLeadership(true, e.cfg.Identity, now)
		return nil
	}

	if holder != "" && !isLeaseExpired(lease.Spec, now, e.cfg.LeaseDuration) {
		e.setLeadership(false, holder, time.Time{})
		return nil
	}

	// Lease is empty or expired: attempt optimistic takeover.
	lease.APIVersion = "coordination.k8s.io/v1"
	lease.Kind = "Lease"
	lease.Spec.HolderIdentity = e.cfg.Identity
	lease.Spec.LeaseDurationSeconds = leaseSec
	lease.Spec.AcquireTime = nowStr
	lease.Spec.RenewTime = nowStr
	lease.Spec.LeaseTransitions++

	code, err := e.writeLease(ctx, http.MethodPut, e.leaseURL, *lease)
	if err != nil {
		// 409 Conflict means another replica claimed the expired Lease first.
		if code == http.StatusConflict {
			e.setLeadership(false, holder, time.Time{})
			return nil
		}
		return err
	}
	e.setLeadership(true, e.cfg.Identity, now)
	return nil
}

// releaseBestEffort clears holderIdentity on the Lease during graceful shutdown if
// this instance is still the active holder, ignoring transient API errors.
func (e *K8sLeaseElector) releaseBestEffort(ctx context.Context) {
	lease, status, err := e.getLease(ctx)
	if err != nil || status != http.StatusOK || lease.Spec.HolderIdentity != e.cfg.Identity {
		e.setLeadership(false, "", time.Time{})
		return
	}
	lease.APIVersion = "coordination.k8s.io/v1"
	lease.Kind = "Lease"
	lease.Spec.HolderIdentity = ""
	lease.Spec.RenewTime = e.cfg.Now().UTC().Format(rfc3339MicroFormat)
	_, _ = e.writeLease(ctx, http.MethodPut, e.leaseURL, *lease)
	e.setLeadership(false, "", time.Time{})
}

// getLease fetches the current Lease object from the Kubernetes API server, returning
// (nil, 404, nil) when the Lease does not yet exist.
func (e *K8sLeaseElector) getLease(ctx context.Context) (*k8sLease, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.leaseURL, nil)
	if err != nil {
		return nil, 0, err
	}
	if err := e.setAuthHeader(req); err != nil {
		return nil, 0, err
	}
	resp, err := e.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, http.StatusNotFound, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("GET lease returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var lease k8sLease
	if err := json.Unmarshal(body, &lease); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decode lease JSON: %w", err)
	}
	return &lease, http.StatusOK, nil
}

// writeLease creates (POST) or updates (PUT) the Lease JSON object and returns the HTTP status code.
func (e *K8sLeaseElector) writeLease(ctx context.Context, method, url string, lease k8sLease) (int, error) {
	encoded, err := json.Marshal(lease)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(encoded))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := e.setAuthHeader(req); err != nil {
		return 0, err
	}

	resp, err := e.cfg.HTTPClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return resp.StatusCode, fmt.Errorf("%s lease returned HTTP %d: %s", method, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.StatusCode, nil
}

// setAuthHeader attaches the Bearer service-account token to req when configured.
// When TokenProvider is set, it is invoked on every request so rotated projected tokens
// are picked up automatically.
func (e *K8sLeaseElector) setAuthHeader(req *http.Request) error {
	if e.cfg.TokenProvider != nil {
		token, err := e.cfg.TokenProvider()
		if err != nil {
			return fmt.Errorf("read lease auth token: %w", err)
		}
		token = strings.TrimSpace(token)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return nil
	}
	if e.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+e.cfg.Token)
	}
	return nil
}

// isLeaseExpired reports whether a Lease's renewal window has elapsed at now.
// Missing or unparseable renewTime values are treated as expired so recovery can proceed.
func isLeaseExpired(spec k8sLeaseSpec, now time.Time, defaultDuration time.Duration) bool {
	if spec.RenewTime == "" {
		return true
	}
	renewed, err := parseLeaseTime(spec.RenewTime)
	if err != nil {
		return true
	}
	dur := defaultDuration
	if spec.LeaseDurationSeconds > 0 {
		dur = time.Duration(spec.LeaseDurationSeconds) * time.Second
	}
	return !renewed.Add(dur).After(now)
}

// parseLeaseTime parses Kubernetes Lease timestamps in RFC3339Nano or RFC3339 format.
func parseLeaseTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}
