package main

import (
	"flag"
	"io"
	"testing"
)

func TestRegisterInitFlags(t *testing.T) {
	defaults := initFlagDefaults{
		oscarEndpoint:     "https://localhost.direct",
		oscarCluster:      "local",
		modelName:         "qwen2-5-05b-instruct",
		namespace:         "oscar-svc",
		httpPort:          9091,
		grpcPort:          9002,
		workerWaitTimeout: 30,
	}

	t.Run("defaults set kubernetes pod build and default epp image", func(t *testing.T) {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse(nil); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if opts.noBuild {
			t.Fatal("expected noBuild=false by default")
		}
		if opts.eppImage != "oscar-inferencemesh-epp:latest" {
			t.Fatalf("eppImage = %q, want %q", opts.eppImage, "oscar-inferencemesh-epp:latest")
		}
	})

	t.Run("accepts --no-build and --epp-image", func(t *testing.T) {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse([]string{"--no-build", "--epp-image", "ghcr.io/example/epp:v1"}); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if !opts.noBuild {
			t.Fatal("expected noBuild=true")
		}
		if opts.eppImage != "ghcr.io/example/epp:v1" {
			t.Fatalf("eppImage = %q, want %q", opts.eppImage, "ghcr.io/example/epp:v1")
		}
	})

	t.Run("rejects removed --docker flag", func(t *testing.T) {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse([]string{"--docker"}); err == nil {
			t.Fatal("expected --docker flag to be rejected as unknown")
		}
	})

	t.Run("accepts --replicas and env port precedence", func(t *testing.T) {
		t.Setenv("EPP_HTTP_PORT", "9191")
		t.Setenv("EPP_GRPC_PORT", "9102")
		t.Setenv("EPP_REPLICAS", "2")
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var opts initOptions
		registerInitFlags(fs, &opts, defaults)

		if err := fs.Parse(nil); err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		if opts.httpPort != 9191 || opts.grpcPort != 9102 || opts.replicas != 2 {
			t.Fatalf("got http=%d grpc=%d replicas=%d, want 9191/9102/2", opts.httpPort, opts.grpcPort, opts.replicas)
		}
	})
}

func TestIsUnpinnedOrLocalImage(t *testing.T) {
	tests := []struct {
		image string
		want  bool
	}{
		{"oscar-inferencemesh-epp:latest", true},
		{"oscar-inferencemesh-epp:v0.2.0", true},
		{"ghcr.io/grycap/oscar-inferencemesh-epp:latest", true},
		{"ghcr.io/grycap/oscar-inferencemesh-epp:v0.2.0", false},
	}
	for _, tt := range tests {
		if got := isUnpinnedOrLocalImage(tt.image); got != tt.want {
			t.Fatalf("isUnpinnedOrLocalImage(%q) = %v, want %v", tt.image, got, tt.want)
		}
	}
}
