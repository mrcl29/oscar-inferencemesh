//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"github.com/grycap/oscar-inferencemesh/src/internal/application"
	"github.com/grycap/oscar-inferencemesh/src/internal/config"
	"github.com/grycap/oscar-inferencemesh/src/internal/domain"
	"github.com/grycap/oscar-inferencemesh/src/internal/infrastructure/extproc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

var (
	buildOnce sync.Once
	buildErr  error
	builtDir  string
	eppBin    string
	cliBin    string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if builtDir != "" {
		_ = os.RemoveAll(builtDir)
	}
	os.Exit(code)
}

func repoSrcDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	return filepath.Clean(filepath.Join(dir, ".."))
}

func repoRootDir(t *testing.T) string {
	t.Helper()
	return filepath.Clean(filepath.Join(repoSrcDir(t), ".."))
}

func buildBinariesOnce(t *testing.T) (string, string) {
	t.Helper()
	buildOnce.Do(func() {
		srcDir := repoSrcDir(t)
		dir, err := os.MkdirTemp("", "oscar-im-e2e-bins-*")
		if err != nil {
			buildErr = err
			return
		}
		builtDir = dir
		eppBin = filepath.Join(dir, "epp")
		cliBin = filepath.Join(dir, "oscar-im")

		for _, target := range []struct {
			out string
			pkg string
		}{
			{eppBin, "./cmd/epp"},
			{cliBin, "./cmd/oscar-im"},
		} {
			cmd := exec.Command("go", "build", "-o", target.out, target.pkg)
			cmd.Dir = srcDir
			out, err := cmd.CombinedOutput()
			if err != nil {
				buildErr = fmt.Errorf("build %s failed: %w\n%s", target.pkg, err, string(out))
				return
			}
		}
	})
	if buildErr != nil {
		t.Fatalf("failed to build E2E binaries: %v", buildErr)
	}
	return cliBin, eppBin
}

func runBinary(t *testing.T, bin string, env []string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runBinarySplit(t *testing.T, bin string, env []string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), env...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

type mockVLLMWorker struct {
	server    *httptest.Server
	name      string
	host      string
	port      int
	mu        sync.Mutex
	kv        float64
	waiting   int
	running   int
	delay     time.Duration
	malformed string
	hits      atomic.Int64
}

func newMockVLLMWorker(t *testing.T, name string, kv float64, waiting, running int) *mockVLLMWorker {
	t.Helper()
	w := &mockVLLMWorker{
		name:    name,
		kv:      kv,
		waiting: waiting,
		running: running,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/metrics", func(rw http.ResponseWriter, _ *http.Request) {
		w.mu.Lock()
		delay := w.delay
		malformed := w.malformed
		kvVal := w.kv
		waitVal := w.waiting
		runVal := w.running
		w.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if malformed != "" {
			_, _ = rw.Write([]byte(malformed))
			return
		}
		rw.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = fmt.Fprintf(rw,
			"# TYPE vllm:kv_cache_usage_perc gauge\n"+
				"vllm:kv_cache_usage_perc{engine=\"0\",model_name=\"qwen2-5-05b-instruct\"} %f\n"+
				"# TYPE vllm:num_requests_waiting gauge\n"+
				"vllm:num_requests_waiting{engine=\"0\",model_name=\"qwen2-5-05b-instruct\"} %d\n"+
				"# TYPE vllm:num_requests_running gauge\n"+
				"vllm:num_requests_running{engine=\"0\",model_name=\"qwen2-5-05b-instruct\"} %d\n",
			kvVal, waitVal, runVal,
		)
	})
	mux.HandleFunc("/v1/chat/completions", func(rw http.ResponseWriter, _ *http.Request) {
		w.hits.Add(1)
		rw.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(rw, `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"served-by:%s"},"finish_reason":"stop"}]}`, w.name)
	})

	w.server = httptest.NewServer(mux)
	t.Cleanup(w.server.Close)
	u, err := url.Parse(w.server.URL)
	if err != nil {
		t.Fatalf("parse mock worker url: %v", err)
	}
	h, pStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split mock worker hostport: %v", err)
	}
	p, err := strconv.Atoi(pStr)
	if err != nil {
		t.Fatalf("atoi mock worker port: %v", err)
	}
	w.host = h
	w.port = p
	return w
}

func (w *mockVLLMWorker) setMetrics(kv float64, waiting, running int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.kv = kv
	w.waiting = waiting
	w.running = running
}

func (w *mockVLLMWorker) setMalformed(body string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.malformed = body
}

func (w *mockVLLMWorker) setDelay(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.delay = d
}

func (w *mockVLLMWorker) endpoint(modelName string) domain.WorkerEndpoint {
	return w.endpointInCluster("", modelName)
}

func (w *mockVLLMWorker) endpointInCluster(clusterID, modelName string) domain.WorkerEndpoint {
	return domain.WorkerEndpoint{
		ClusterID: clusterID,
		Name:      w.name,
		Address:   w.host,
		Port:      w.port,
		Namespace: "oscar-svc",
		ModelName: modelName,
		Ready:     true,
	}
}

type staticDiscovery struct {
	mu        sync.RWMutex
	endpoints []domain.WorkerEndpoint
	err       error
}

func (s *staticDiscovery) ListEndpoints(context.Context, string) ([]domain.WorkerEndpoint, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.err != nil {
		return nil, s.err
	}
	out := make([]domain.WorkerEndpoint, len(s.endpoints))
	copy(out, s.endpoints)
	return out, nil
}

func (s *staticDiscovery) set(endpoints []domain.WorkerEndpoint, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endpoints = endpoints
	s.err = err
}

type mockOscarServer struct {
	server    *httptest.Server
	mu        sync.Mutex
	clusterID string
	services  map[string]map[string]any
	putCalls  int
	failGet   bool
	failPut   bool
	lastAuth  string
}

func newMockOscarServer(t *testing.T, useTLS bool, clusterID string, services map[string]map[string]any) *mockOscarServer {
	t.Helper()
	m := &mockOscarServer{
		clusterID: clusterID,
		services:  services,
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.lastAuth = r.Header.Get("Authorization")
		failGet := m.failGet
		failPut := m.failPut
		m.mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/system/info":
			if failGet {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("oscar info failure"))
				return
			}
			_, _ = w.Write([]byte(`{"version":"4.4.0","git_commit":"d7053064"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/system/services":
			if failGet {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("oscar list failure"))
				return
			}
			m.mu.Lock()
			list := make([]map[string]any, 0, len(m.services))
			for _, svc := range m.services {
				list = append(list, svc)
			}
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/system/services/"):
			if failGet {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("oscar get failure"))
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/system/services/")
			m.mu.Lock()
			svc, ok := m.services[name]
			m.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(svc)
		case r.Method == http.MethodPut && r.URL.Path == "/system/services":
			m.mu.Lock()
			m.putCalls++
			if failPut {
				m.mu.Unlock()
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("oscar put failure"))
				return
			}
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				m.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if name, ok := payload["name"].(string); ok && name != "" {
				m.services[name] = payload
			}
			m.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	if useTLS {
		m.server = httptest.NewTLSServer(handler)
	} else {
		m.server = httptest.NewServer(handler)
	}
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockOscarServer) getPutCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.putCalls
}

func (m *mockOscarServer) getLastAuth() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastAuth
}

type liveEPPStack struct {
	grpcAddr   string
	httpServer *httptest.Server
	grpcServer *grpc.Server
}

func startRealEPPStack(
	t *testing.T,
	settings config.Settings,
	picker *application.EndpointPickerService,
	autoscaler *application.AutoscalerOrchestrator,
) *liveEPPStack {
	t.Helper()
	settings.GRPCExtProcPort = 0
	grpcSrv, lis, err := extproc.StartGrpcServer(settings, picker)
	if err != nil {
		t.Fatalf("StartGrpcServer failed: %v", err)
	}
	go func() { _ = grpcSrv.Serve(lis) }()

	httpSrv := extproc.NewServer(settings, picker, autoscaler)
	ts := httptest.NewServer(httpSrv.Handler())

	t.Cleanup(func() {
		ts.Close()
		grpcSrv.Stop()
	})
	return &liveEPPStack{
		grpcAddr:   lis.Addr().String(),
		httpServer: ts,
		grpcServer: grpcSrv,
	}
}

func callExtProcFullDuplexErr(
	addr string,
	reqHeaders map[string]string,
	reqBody []byte,
	respBody []byte,
) (reqMutated map[string]string, removedReqHeaders []string, respMutated map[string]string, immediateStatus uint32, immediateBody string, dynDest string, err error) {
	creds := credentials.NewTLS(&tls.Config{
		InsecureSkipVerify: true, // matches Envoy InferencePool UpstreamTlsContext
		NextProtos:         []string{"h2"},
	})
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, nil, nil, 0, "", "", fmt.Errorf("grpc.NewClient failed: %w", err)
	}
	defer conn.Close()

	client := extprocv3.NewExternalProcessorClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream, err := client.Process(ctx)
	if err != nil {
		return nil, nil, nil, 0, "", "", fmt.Errorf("Process RPC failed: %w", err)
	}

	hdrs := make([]*corev3.HeaderValue, 0, len(reqHeaders))
	for k, v := range reqHeaders {
		hdrs = append(hdrs, &corev3.HeaderValue{Key: k, RawValue: []byte(v)})
	}
	if err := stream.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_RequestHeaders{
			RequestHeaders: &extprocv3.HttpHeaders{Headers: &corev3.HeaderMap{Headers: hdrs}},
		},
	}); err != nil {
		return nil, nil, nil, 0, "", "", fmt.Errorf("send RequestHeaders: %w", err)
	}
	firstResp, err := stream.Recv()
	if err != nil {
		return nil, nil, nil, 0, "", "", fmt.Errorf("recv RequestHeaders response: %w", err)
	}
	if imm := firstResp.GetImmediateResponse(); imm != nil {
		_ = stream.CloseSend()
		return nil, nil, nil, uint32(imm.GetStatus().GetCode()), string(imm.GetBody()), "", nil
	}

	reqMutated = map[string]string{}
	if hm := firstResp.GetRequestHeaders().GetResponse().GetHeaderMutation(); hm != nil {
		for _, opt := range hm.GetSetHeaders() {
			if opt.GetHeader().GetValue() != "" {
				return nil, nil, nil, 0, "", "", fmt.Errorf("expected empty Value when RawValue is set for %s", opt.GetHeader().GetKey())
			}
			reqMutated[opt.GetHeader().GetKey()] = string(opt.GetHeader().GetRawValue())
		}
		removedReqHeaders = hm.GetRemoveHeaders()
	}
	if lb := firstResp.GetDynamicMetadata().GetFields()["envoy.lb"].GetStructValue(); lb != nil {
		dynDest = lb.GetFields()[extproc.DestinationEndpointHeader].GetStringValue()
	}

	// Send remaining FULL_DUPLEX_STREAMED phases.
	phases := []*extprocv3.ProcessingRequest{
		{Request: &extprocv3.ProcessingRequest_RequestBody{RequestBody: &extprocv3.HttpBody{Body: reqBody, EndOfStream: true}}},
		{Request: &extprocv3.ProcessingRequest_RequestTrailers{RequestTrailers: &extprocv3.HttpTrailers{}}},
		{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: &extprocv3.HttpHeaders{}}},
		{Request: &extprocv3.ProcessingRequest_ResponseBody{ResponseBody: &extprocv3.HttpBody{Body: respBody, EndOfStream: true}}},
		{Request: &extprocv3.ProcessingRequest_ResponseTrailers{ResponseTrailers: &extprocv3.HttpTrailers{}}},
	}
	respMutated = map[string]string{}
	for _, p := range phases {
		if err := stream.Send(p); err != nil {
			return nil, nil, nil, 0, "", "", fmt.Errorf("send phase %T: %w", p.Request, err)
		}
		r, err := stream.Recv()
		if err != nil {
			return nil, nil, nil, 0, "", "", fmt.Errorf("recv phase %T: %w", p.Request, err)
		}
		if rh := r.GetResponseHeaders(); rh != nil {
			if hm := rh.GetResponse().GetHeaderMutation(); hm != nil {
				for _, opt := range hm.GetSetHeaders() {
					if opt.GetHeader().GetValue() != "" {
						return nil, nil, nil, 0, "", "", fmt.Errorf("expected empty Value on ResponseHeaders mutation for %s", opt.GetHeader().GetKey())
					}
					respMutated[opt.GetHeader().GetKey()] = string(opt.GetHeader().GetRawValue())
				}
			}
		}
	}
	_ = stream.CloseSend()
	return reqMutated, removedReqHeaders, respMutated, 0, "", dynDest, nil
}

func callExtProcFullDuplex(
	t *testing.T,
	addr string,
	reqHeaders map[string]string,
	reqBody []byte,
	respBody []byte,
) (reqMutated map[string]string, removedReqHeaders []string, respMutated map[string]string, immediateStatus uint32, immediateBody string, dynDest string) {
	t.Helper()
	var err error
	reqMutated, removedReqHeaders, respMutated, immediateStatus, immediateBody, dynDest, err = callExtProcFullDuplexErr(addr, reqHeaders, reqBody, respBody)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return reqMutated, removedReqHeaders, respMutated, immediateStatus, immediateBody, dynDest
}
