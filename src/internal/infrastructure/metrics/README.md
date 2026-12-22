# EPP vLLM Metrics Adapter (`src/internal/infrastructure/metrics`)

This package implements `domain.MetricsCollectorPort` to scrape real-time Prometheus telemetry from vLLM worker replicas.

## Files

| File                                                                                                                                    | Type      | Description                                                                                                                                                                      |
| :-------------------------------------------------------------------------------------------------------------------------------------- | :-------- | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`vllm_metrics_scraper.go`](vllm_metrics_scraper.go) | Go Source | Scrapes `http://<pod-ip>:8000/metrics` with bounded concurrency, singleflight coalescing, and freshness-aware caching. Strictly parses required vLLM v0/v1 gauges (`vllm:gpu_cache_usage_perc`, `vllm:cpu_cache_usage_perc`, `vllm:kv_cache_usage_perc`, `vllm:num_requests_waiting`, and `vllm:num_requests_running`), marking missing, malformed, non-finite, or negative payloads as `Reachable: false`. `WaitingRequests` tracks queued **requests**, not queued tokens. |
| [`vllm_metrics_scraper_test.go`](vllm_metrics_scraper_test.go) | Go Test | Table-driven parser/HTTP error tests, bounded concurrency, context cancellation, singleflight coalescing, and deterministic fake-clock cache freshness/backoff tests. |
