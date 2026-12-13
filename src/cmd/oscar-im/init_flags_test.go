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
}
