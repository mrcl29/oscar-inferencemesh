---
title: "Routing & Telemetry"
description: "Routing modes, composite scoring formula, tie-breaking, freshness checks, strict vLLM v0/v1 Prometheus scraping, and 3-tier singleflight caching."
weight: 30
---

EPP selects the best worker pod on every request using validated, freshness-checked vLLM Prometheus telemetry cached through a bounded singleflight pipeline.

## Routing Modes

| Mode (`EPP_ROUTING_MODE`)         | Selection Rule                                                                             | Default Weights / Notes                                                       |
| :-------------------------------- | :----------------------------------------------------------------------------------------- | :---------------------------------------------------------------------------- |
| **`composite_score`** _(default)_ | Minimum weighted saturation score: `kv * w_kv + waiting * w_waiting + running * w_running` | `EPP_WEIGHT_KV=1.0`, `EPP_WEIGHT_WAITING=0.5`, `EPP_WEIGHT_RUNNING=0.1`       |
| **`least_kv_cache`**              | Minimum KV-cache usage percentage (`0.0–1.0`)                                              | Prioritizes memory headroom to avoid KV preemption                            |
| **`least_queue_depth`**           | Minimum waiting request count (`vllm:num_requests_waiting`)                                | Prioritizes immediate queueing delay (**requests**, not tokens)               |
| **`pass_through`**                | Does not set `x-gateway-destination-endpoint` (strips any spoofed header)                  | Baseline mode that disables endpoint steering while keeping `ext_proc` active |

## Freshness Window, Tie-Breaking & Fallback

1. **Freshness check:** A metric snapshot is considered fresh only when:
   ```text
   -5s <= (now - ScrapedAt) <= MetricsMaxAge
   ```
   `MetricsMaxAge` defaults to `10s`. The `-5s` floor tolerates minor clock skew across nodes while rejecting corrupt future timestamps.
2. **Tie-breaking (`scoreEpsilon = 1e-9`):** Candidates whose scores fall within `1e-9` of the minimum are treated as tied and rotated deterministically using an atomic round-robin counter (`rrCounter`).
3. **All-stale fallback:** If zero ready workers have fresh metrics, EPP never fails a healthy request — it falls back deterministically to **`fallback_rr`** (round-robin across ready candidates).

## vLLM Telemetry Scraper

`VllmPrometheusAdapter` parses Prometheus text exposition from `http://<worker-ip>:8000/metrics` with strict validation so malformed or partially scraped payloads can never poison routing decisions.

### Supported Metric Groups (v0 & v1)

All **3 metric groups** must be present for a scrape to be accepted as reachable/fresh:

| Group                | Accepted Prometheus Names                                                            | Combination Rule                                      | Validation                                          |
| :------------------- | :----------------------------------------------------------------------------------- | :---------------------------------------------------- | :-------------------------------------------------- |
| **KV-cache usage**   | `vllm:gpu_cache_usage_perc`, `vllm:cpu_cache_usage_perc`, `vllm:kv_cache_usage_perc` | Takes **max** across present names                    | Finite float; rejects `NaN`, `±Inf`, negative       |
| **Waiting queue**    | `vllm:num_requests_waiting`                                                          | Summed across samples (**request count**, NOT tokens) | Finite non-negative integer; `int32` overflow check |
| **Running requests** | `vllm:num_requests_running`                                                          | Summed across samples                                 | Finite non-negative integer; `int32` overflow check |

Any `NaN`, `±Inf`, negative value, non-integer count, or malformed line causes that scrape to be rejected cleanly.

### Safety Limits & 3-Tier Singleflight Cache

| Guard / Parameter           | Value                              | Purpose                                                            |
| :-------------------------- | :--------------------------------- | :----------------------------------------------------------------- |
| **Bounded concurrency**     | `8` concurrent scrapes             | Prevents scrape storms on large worker pools                       |
| **Response body cap**       | `2 MiB`                            | Bounds memory per worker scrape                                    |
| **Scanner line cap**        | `1 MiB`                            | Prevents oversized Prometheus lines from OOMing EPP                |
| **Default scrape timeout**  | `1500ms`                           | Bounds slow or wedged worker `/metrics` endpoints                  |
| **Default `MetricsMaxAge`** | `10s`                              | Maximum snapshot age accepted for routing/autoscaling              |
| **Refresh interval**        | `min(maxAge/2, 2s)`, floor `100ms` | Background refresh cadence keeping cache warm                      |
| **Singleflight coalescing** | Per-endpoint `inFlight` flight map | Coalesces concurrent callers requesting the same worker            |
| **Context detachment**      | Runs on adapter `baseCtx`          | Prevents one canceled client request from aborting a shared scrape |
| **Cache pruning**           | Threshold `128` entries            | Reclaims entries for terminated worker pods                        |

## Next Step

Understand how the same validated telemetry drives scale-to-zero and hysteresis autoscaling in **[Autoscaling & Lifecycle]({{< relref "/architecture/autoscaling-and-lifecycle.md" >}})**.
