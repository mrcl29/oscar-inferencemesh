package domain

import (
	"math"
	"strconv"
	"testing"
)

func TestWorkerEndpointSocketAddress(t *testing.T) {
	tests := []struct {
		name string
		ep   WorkerEndpoint
		want string
	}{
		{
			name: "ipv4",
			ep:   WorkerEndpoint{Address: "10.244.0.15", Port: 8000},
			want: "10.244.0.15:8000",
		},
		{
			name: "ipv6_unbracketed",
			ep:   WorkerEndpoint{Address: "2001:db8::1", Port: 8000},
			want: "[2001:db8::1]:8000",
		},
		{
			name: "ipv6_loopback_unbracketed",
			ep:   WorkerEndpoint{Address: "::1", Port: 9002},
			want: "[::1]:9002",
		},
		{
			name: "ipv6_already_bracketed",
			ep:   WorkerEndpoint{Address: "[2001:db8::1]", Port: 8000},
			want: "[2001:db8::1]:8000",
		},
		{
			name: "hostname",
			ep:   WorkerEndpoint{Address: "worker-0.oscar-svc.svc.cluster.local", Port: 8080},
			want: "worker-0.oscar-svc.svc.cluster.local:8080",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.ep.SocketAddress(); got != tt.want {
				t.Fatalf("SocketAddress() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestItoa(t *testing.T) {
	tests := []struct {
		name  string
		value int
		want  string
	}{
		{name: "zero", value: 0, want: "0"},
		{name: "positive", value: 8000, want: "8000"},
		{name: "negative_one", value: -1, want: "-1"},
		{name: "max_int", value: math.MaxInt, want: strconv.Itoa(math.MaxInt)},
		{name: "min_int", value: math.MinInt, want: strconv.Itoa(math.MinInt)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := itoa(tt.value); got != tt.want {
				t.Fatalf("itoa(%d) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}
