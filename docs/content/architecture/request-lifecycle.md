---
title: "Request Lifecycle"
description: "All 6 Envoy ext_proc bidirectional streaming phases, header mutations, dynamic metadata, anti-spoofing, and 503 error responses."
weight: 20
---

Every inference request entering Envoy AI Gateway passes through EPP's bidirectional TLS gRPC `ext_proc` stream (`:9002`). EPP handles all **6 `ext_proc` processing phases** cleanly so streaming SSE tokens pass through with minimal buffering and zero destination-header leakage.

## 6-Phase `ext_proc` Sequence Diagram

```mermaid
sequenceDiagram
    autonumber
    participant Client
    participant Envoy as Envoy AI Gateway
    participant EPP as EPP gRPC ext_proc (:9002)
    participant Worker as Selected vLLM Worker (:8000)

    Client->>Envoy: POST /v1/chat/completions (model)
    Envoy->>EPP: 1. RequestHeaders (incl. x-ai-eg-model)
    Note over EPP: Discover ready pods, scrape/read cached metrics,<br/>select endpoint (or coalesce cold start if 0 workers)
    EPP-->>Envoy: HeaderMutation (RawValue, OVERWRITE_IF_EXISTS_OR_ADD)<br/>x-gateway-destination-endpoint = podIP:8000<br/>+ envoy.lb dynamic metadata
    Envoy->>EPP: 2. RequestBody (FULL_DUPLEX_STREAMED)
    EPP-->>Envoy: Streamed body response (pass-through)
    Envoy->>EPP: 3. RequestTrailers
    EPP-->>Envoy: Empty TrailersResponse
    Envoy->>Worker: Forward request to selected worker pod
    Worker-->>Envoy: Streaming SSE response headers
    Envoy->>EPP: 4. ResponseHeaders
    Note over EPP: Emit ONLY x-oscar-epp-* headers.<br/>Never echo x-gateway-destination-endpoint!
    EPP-->>Envoy: HeaderMutation (x-oscar-epp-*)
    Worker-->>Envoy: Streaming SSE token chunks
    Envoy->>EPP: 5. ResponseBody (FULL_DUPLEX_STREAMED)
    EPP-->>Envoy: Streamed body response (pass-through)
    Envoy->>EPP: 6. ResponseTrailers
    EPP-->>Envoy: Empty TrailersResponse
    Envoy-->>Client: Final SSE response + x-oscar-epp-* headers
```

## Phase-by-Phase Behavior

| Phase                     | Mode                   | EPP Action                                                                                                                                                                                    |
| :------------------------ | :--------------------- | :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **1. `RequestHeaders`**   | Immediate decision     | Extracts model name, invokes `EndpointPickerService`, sets or strips `x-gateway-destination-endpoint` using `RawValue` + `OVERWRITE_IF_EXISTS_OR_ADD`, and emits `envoy.lb` dynamic metadata. |
| **2. `RequestBody`**      | `FULL_DUPLEX_STREAMED` | Streams body chunks straight through without buffering the prompt in EPP memory.                                                                                                              |
| **3. `RequestTrailers`**  | Pass-through           | Returns an empty `TrailersResponse`.                                                                                                                                                          |
| **4. `ResponseHeaders`**  | Diagnostic mutation    | Adds safe `x-oscar-epp-*` headers from the stored `RoutingDecision`. Explicitly blocks `x-gateway-destination-endpoint` and any non-`x-oscar-epp-` header.                                    |
| **5. `ResponseBody`**     | `FULL_DUPLEX_STREAMED` | Streams SSE completion tokens straight through to preserve true TTFT and TPOT.                                                                                                                |
| **6. `ResponseTrailers`** | Pass-through           | Returns an empty `TrailersResponse`.                                                                                                                                                          |

## Header Mutation & Anti-Spoofing Rules

- Mutations encode values with **`RawValue`** (byte slice) rather than string `Value` fields for strict Envoy compatibility.
- Header updates use **`HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD`**.
- If no worker is selected (for example, `pass_through` mode), any caller-supplied **`x-gateway-destination-endpoint` is stripped** via `RemoveHeaders`.
- On `ResponseHeaders`, EPP enforces `strings.HasPrefix(strings.ToLower(k), "x-oscar-epp-")` and explicitly skips `x-gateway-destination-endpoint`.

## Dynamic Metadata (`envoy.lb`)

EPP emits structured metadata under namespace `envoy.lb` so downstream Envoy filters, access logs, and telemetry pipelines can observe the routing decision alongside header mutations.

## Error & Capacity Responses

When EPP cannot route a request, it returns an immediate HTTP response from `ext_proc` instead of letting Envoy hang or hit an invalid endpoint:

| Condition                                                   | HTTP Status                 | Reason / Behavior                                                           |
| :---------------------------------------------------------- | :-------------------------- | :-------------------------------------------------------------------------- |
| **0 ready workers (after wait/cold-start timeout)**         | `503 Service Unavailable`   | `no_ready_workers`                                                          |
| **Kubernetes discovery error**                              | `503 Service Unavailable`   | `discovery_error:<detail>`                                                  |
| **EPP pod scaled to `0` (upstream Envoy Gateway `v1.9.3`)** | `500 Internal Server Error` | `ext_proc_error_gRPC_error_14` (recovers cleanly to `200` when EPP returns) |

## TLS Negotiation (`:9002`)

`GrpcExtProcServer` generates an ephemeral in-memory **ECDSA P-256** self-signed certificate on startup:

- **TLS version:** `1.2+`
- **ALPN:** `h2`
- **SANs:** `oscar-inferencemesh-epp` service FQDNs, `localhost`, `127.0.0.1`, `::1`

## Next Step

See how EPP scrapes vLLM metrics and computes routing scores in **[Routing & Telemetry]({{< relref "/architecture/routing-and-telemetry.md" >}})**.
