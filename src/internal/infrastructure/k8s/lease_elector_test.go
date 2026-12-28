package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestK8sLeaseElector_StateMachine(t *testing.T) {
	baseTime := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name            string
		initialLease    *k8sLease
		postStatus      int
		putStatus       int
		now             time.Time
		wantLeader      bool
		wantHolder      string
		wantTransitions int32
	}{
		{
			name:         "acquires_on_404_via_post",
			initialLease: nil,
			postStatus:   http.StatusCreated,
			now:          baseTime,
			wantLeader:   true,
			wantHolder:   "pod-a",
		},
		{
			name:         "loses_race_on_409_post",
			initialLease: nil,
			postStatus:   http.StatusConflict,
			now:          baseTime,
			wantLeader:   false,
		},
		{
			name: "renews_own_lease",
			initialLease: &k8sLease{
				Metadata: k8sLeaseMeta{Name: "epp-leader", Namespace: "oscar-svc", ResourceVersion: "10"},
				Spec: k8sLeaseSpec{
					HolderIdentity:       "pod-a",
					LeaseDurationSeconds: 15,
					AcquireTime:          baseTime.Add(-10 * time.Second).Format(rfc3339MicroFormat),
					RenewTime:            baseTime.Add(-5 * time.Second).Format(rfc3339MicroFormat),
				},
			},
			putStatus:  http.StatusOK,
			now:        baseTime,
			wantLeader: true,
			wantHolder: "pod-a",
		},
		{
			name: "stays_follower_when_foreign_lease_unexpired",
			initialLease: &k8sLease{
				Metadata: k8sLeaseMeta{Name: "epp-leader", Namespace: "oscar-svc", ResourceVersion: "11"},
				Spec: k8sLeaseSpec{
					HolderIdentity:       "pod-b",
					LeaseDurationSeconds: 15,
					RenewTime:            baseTime.Add(-5 * time.Second).Format(rfc3339MicroFormat),
				},
			},
			now:        baseTime,
			wantLeader: false,
			wantHolder: "pod-b",
		},
		{
			name: "takes_over_expired_foreign_lease_and_increments_transitions",
			initialLease: &k8sLease{
				Metadata: k8sLeaseMeta{Name: "epp-leader", Namespace: "oscar-svc", ResourceVersion: "12"},
				Spec: k8sLeaseSpec{
					HolderIdentity:       "pod-b",
					LeaseDurationSeconds: 15,
					RenewTime:            baseTime.Add(-20 * time.Second).Format(rfc3339MicroFormat),
					LeaseTransitions:     2,
				},
			},
			putStatus:       http.StatusOK,
			now:             baseTime,
			wantLeader:      true,
			wantHolder:      "pod-a",
			wantTransitions: 3,
		},
		{
			name: "conflict_on_takeover_stays_follower",
			initialLease: &k8sLease{
				Metadata: k8sLeaseMeta{Name: "epp-leader", Namespace: "oscar-svc", ResourceVersion: "12"},
				Spec: k8sLeaseSpec{
					HolderIdentity:       "pod-b",
					LeaseDurationSeconds: 15,
					RenewTime:            baseTime.Add(-20 * time.Second).Format(rfc3339MicroFormat),
					LeaseTransitions:     2,
				},
			},
			putStatus:  http.StatusConflict,
			now:        baseTime,
			wantLeader: false,
			wantHolder: "pod-b",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			current := tt.initialLease
			var lastWritten *k8sLease

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method {
				case http.MethodGet:
					if current == nil {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_ = json.NewEncoder(w).Encode(current)
				case http.MethodPost:
					var l k8sLease
					_ = json.NewDecoder(r.Body).Decode(&l)
					if tt.postStatus == http.StatusConflict {
						w.WriteHeader(http.StatusConflict)
						return
					}
					lastWritten = &l
					current = &l
					w.WriteHeader(tt.postStatus)
					_ = json.NewEncoder(w).Encode(l)
				case http.MethodPut:
					var l k8sLease
					_ = json.NewDecoder(r.Body).Decode(&l)
					if tt.putStatus == http.StatusConflict {
						w.WriteHeader(http.StatusConflict)
						return
					}
					lastWritten = &l
					current = &l
					w.WriteHeader(tt.putStatus)
					_ = json.NewEncoder(w).Encode(l)
				}
			}))
			defer srv.Close()

			elector, err := NewK8sLeaseElector(LeaseElectorConfig{
				Namespace:     "oscar-svc",
				LeaseName:     "epp-leader",
				Identity:      "pod-a",
				APIServer:     srv.URL,
				Token:         "sa-token",
				HTTPClient:    srv.Client(),
				LeaseDuration: 15 * time.Second,
				Now:           func() time.Time { return tt.now },
			})
			if err != nil {
				t.Fatalf("NewK8sLeaseElector: %v", err)
			}

			if err := elector.tryAcquireOrRenew(context.Background()); err != nil {
				t.Fatalf("tryAcquireOrRenew: %v", err)
			}
			if elector.IsLeader() != tt.wantLeader {
				t.Fatalf("IsLeader = %v, want %v", elector.IsLeader(), tt.wantLeader)
			}
			if elector.HolderIdentity() != tt.wantHolder {
				t.Fatalf("HolderIdentity = %q, want %q", elector.HolderIdentity(), tt.wantHolder)
			}
			if tt.wantTransitions > 0 && (lastWritten == nil || lastWritten.Spec.LeaseTransitions != tt.wantTransitions) {
				t.Fatalf("LeaseTransitions = %+v, want %d", lastWritten, tt.wantTransitions)
			}
		})
	}
}

func TestK8sLeaseElector_ReleaseOnCancel(t *testing.T) {
	var mu sync.Mutex
	current := &k8sLease{
		Metadata: k8sLeaseMeta{Name: "epp-leader", Namespace: "oscar-svc", ResourceVersion: "1"},
		Spec: k8sLeaseSpec{
			HolderIdentity:       "pod-a",
			LeaseDurationSeconds: 15,
			RenewTime:            time.Now().UTC().Format(rfc3339MicroFormat),
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(current)
		case http.MethodPut:
			var l k8sLease
			_ = json.NewDecoder(r.Body).Decode(&l)
			current = &l
			_ = json.NewEncoder(w).Encode(l)
		}
	}))
	defer srv.Close()

	elector, err := NewK8sLeaseElector(LeaseElectorConfig{
		Namespace:     "oscar-svc",
		LeaseName:     "epp-leader",
		Identity:      "pod-a",
		APIServer:     srv.URL,
		HTTPClient:    srv.Client(),
		LeaseDuration: 15 * time.Second,
		RenewInterval: 20 * time.Millisecond,
		RetryInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewK8sLeaseElector: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		elector.Run(ctx)
	}()

	time.Sleep(30 * time.Millisecond)
	if !elector.IsLeader() {
		t.Fatal("expected elector to acquire lease before cancel")
	}
	cancel()
	<-done

	mu.Lock()
	holderAfter := current.Spec.HolderIdentity
	mu.Unlock()
	if holderAfter != "" {
		t.Fatalf("expected holderIdentity to be released on cancel, got %q", holderAfter)
	}
	if elector.IsLeader() {
		t.Fatal("expected IsLeader=false after cancel")
	}
}
