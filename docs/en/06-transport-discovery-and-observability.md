---
status: Design Baseline
applies_to: Yggdrasil v3
document_type: architecture documentation
last_reviewed: TBD
---

# 06. Transport, Service Discovery, and Observability

> This document describes the protocol-agnostic transport model, REST gateway, security profiles, registry, resolver, balancer, interceptors, middleware, and observability integration.

## 1. Protocol-Agnostic Transport Model

Yggdrasil decouples the RPC framework from concrete network protocols through transport providers. Server-side and client-side transports are registered as capabilities and selected by the assembly plan and Hub.

```go
type TransportServerProvider interface {
    Protocol() string
    NewServer(handle MethodHandle) (Server, error)
}

type TransportClientProvider interface {
    Protocol() string
    NewClient(
        ctx context.Context,
        serviceName string,
        endpoint resolver.Endpoint,
        statsHandler stats.Handler,
        onStateChange OnStateChange,
    ) (Client, error)
}
```

The Hub holds only providers. Concrete server/client instances are created and managed by the relevant runtime subsystem.

## 2. Server / Client Abstractions

### 2.1 Server

```go
type Server interface {
    Start() error
    Handle() error
    Stop(context.Context) error
    Info() ServerInfo
}
```

- `Start`: bind and start listening;
- `Handle`: block and handle requests, usually under an errgroup;
- `Stop`: graceful shutdown;
- `Info`: returns protocol, address, and attributes.

### 2.2 Client

```go
type Client interface {
    NewStream(ctx context.Context, desc *stream.Desc, method string) (stream.ClientStream, error)
    Close() error
    Protocol() string
    State() State
    Connect()
}
```

Connection state: `Idle -> Connecting -> Ready -> TransientFailure -> Shutdown`.

### 2.3 gRPC Wire Compatibility

The built-in `grpc` transport uses grpc-go for HTTP/2 and the gRPC wire
protocol. Compatibility means that a standard grpc-go client can call a
Yggdrasil RPC service, and a Yggdrasil client can call a standard grpc-go
server. It does not mean that grpc-go generated clients, `ServiceDesc` values,
`CallOption` values, or interceptors can be substituted for Yggdrasil APIs.

| Behavior | grpc-go client to Yggdrasil server | Yggdrasil client to grpc-go server |
| --- | --- | --- |
| Unary, client-streaming, server-streaming, bidi | Supported | Supported |
| Protobuf payload and gzip compression | Supported | Supported |
| Ordinary, multi-value, and `-bin` metadata | Supported | Supported |
| Response header and trailer | Supported | Supported |
| gRPC status code, message, and `ErrorInfo` details | Supported | Supported |
| Trailers-only errors | Supported | Supported |
| TLS and mTLS | Supported | Supported |
| Deadline, cancellation, and peer information | Supported | Supported |
| Standard health and reflection services | Supported by the Yggdrasil server | Not promised |

Authority, user-agent, reserved gRPC headers, and binary metadata are left to
grpc-go. Yggdrasil only converts metadata values without changing their
cardinality or bytes. `raw` and `jsonraw` remain Yggdrasil-specific codecs and
are not part of the cross-language compatibility promise.

Health is enabled by default. Reflection is disabled by default and must be
enabled explicitly:

```yaml
yggdrasil:
  transports:
    grpc:
      server:
        address: ":9090"
        health_enabled: true
        reflection_enabled: true
```

`health_enabled: false` disables the health service. A `nil` value means the
default, `true`. Health starts as `NOT_SERVING`; once the server enters
`Serve`, the overall service, registered Yggdrasil RPC services, health, and
enabled reflection services report `SERVING`. Shutdown changes them back to
`NOT_SERVING`. Health and reflection are transport settings and therefore
require a restart when changed.

When health or reflection is enabled, `code_proto` must be `proto`. A forced
non-proto server codec would make standard health and reflection requests
undecodable, so startup fails with a configuration error. Disable both
standard services before selecting a custom server codec.

With reflection enabled, standard tools can discover and probe the server:

```sh
grpcurl -plaintext localhost:9090 list
grpcurl -plaintext localhost:9090 describe grpc.testing.TestService
grpcurl -plaintext -d '{"service":""}' localhost:9090 grpc.health.v1.Health/Check
grpcurl -plaintext -d '{"service":""}' localhost:9090 grpc.health.v1.Health/Watch
grpc_health_probe -addr=localhost:9090
```

For a Yggdrasil unary call, create the response metadata capture context before
invoking the client:

```go
ctx := metadata.WithStreamContext(
    metadata.WithOutContext(context.Background(), metadata.Pairs("trace-id", "abc")),
)
resp, err := client.SayHello(ctx, request)

header, _ := metadata.FromHeaderCtx(ctx)
trailer, _ := metadata.FromTrailerCtx(ctx)
```

For Yggdrasil streaming calls, use the generated stream methods. `Header`
returns the response header, and `Trailer` is read after the terminal `Recv`
or `CloseAndRecv`:

```go
stream, err := client.SayHelloServerStream(ctx, request)
header, err := stream.Header()
for {
    resp, err := stream.Recv()
    if err == io.EOF {
        break
    }
    // handle resp
}
trailer := stream.Trailer()
```

Yggdrasil does not expose grpc-go's native resolver, balancer, xDS, service
config retry/hedging, call-credential, or source-level interceptor APIs. Use
Yggdrasil's resolver, balancer, security profile, and interceptor configuration
instead. Health-aware client-side balancing is likewise not part of this
compatibility contract.

## 3. REST Gateway and Raw HTTP

Business code may register:

- RPC service descriptors;
- REST service descriptors;
- raw HTTP handlers.

REST and Raw HTTP route conflicts must be checked during installation, typically by method + path.

REST RPC handlers must return a non-nil `proto.Message`; nil or a mismatched
type is an Internal error rather than an unchecked assertion. The HTTP client
stream uses one shared response path for `Header` and `RecvMsg`. `Header` before
send returns `FAILED_PRECONDITION`, and a waiting `Header` observes context
cancellation. When a non-200 response body cannot be decoded as an RPC status,
the client exposes only the HTTP status and generic status text, never the raw
response body.

REST peer metadata trusts `X-Forwarded-For` and `X-Real-IP` only when the
socket peer matches `trusted_proxy_cidrs`; the default is an empty list, which
ignores both headers. Configure every proxy hop and select the first untrusted
address while walking the forwarded chain from right to left.

### 3.1 TLS, mTLS, and Request Identity

The REST gateway supports the same App-scoped security profiles as RPC
transports. Select a profile with
`yggdrasil.transports.http.rest.security_profile`. Without a profile, the
gateway serves ordinary HTTP and publishes the existing `insecure` peer identity.
For example, this configuration enables mTLS for both REST RPC and raw HTTP:

```yaml
yggdrasil:
  transports:
    security:
      profiles:
        gateway-tls:
          type: tls
          config:
            server:
              cert_file: <server-certificate.pem>
              key_file: <server-private-key.pem>
              client_ca_file: <client-ca.pem>
              require_client_cert: true
    http:
      rest:
        host: 127.0.0.1
        port: 8443
        security_profile: gateway-tls
```

For server-only TLS, omit `client_ca_file` and `require_client_cert`. The
gateway builds HTTP server security material during construction; App
`Prepare` does not bind a listener. `Start` binds TCP and wraps it with TLS.
An unknown profile, missing request authenticator, unsupported security mode,
or TLS configuration without a server certificate or certificate callback
fails before serving. Profile configuration and profile selection changes
retain the existing restart requirement.

Direct calls to `rest.NewServer` return REST security errors with the original
provider cause available through `errors.Is` and `errors.As`. They expose
`DiagnosticContext() map[string]string` with `target`, `profile`, `reason`, and
`fix`. App converts these failures and invalid profile references to
`assembly.Error`, preserving the cause and diagnostic fields. Prepare failures
use `ErrRuntimeSurfaceUnavailable` with stage `prepare`; profile reference
validation failures during Reload use `ErrRuntimeReconcileFailed` with stage
`reload`.

Request authentication runs before configured `All`, `RPC`, and `Web`
middleware. These middleware, REST RPC interceptors and handlers, and raw HTTP
handlers can all read the same request's `peer.AuthInfo`. For HTTP handlers:

```go
import (
    "net/http"

    "github.com/codesjoy/yggdrasil/v3/transport/support/peer"
    ytls "github.com/codesjoy/yggdrasil/v3/transport/support/security/tls"
)

func handler(w http.ResponseWriter, r *http.Request) {
    if p, ok := peer.FromContext(r.Context()); ok {
        if id := ytls.SPIFFEIDFromPeer(p); id != nil {
            // Use the client's certificate URI in application authorization.
            _ = id
        }
    }
    w.WriteHeader(http.StatusNoContent)
}
```

In an RPC interceptor, pass its `ctx` to `peer.FromContext` instead. The
built-in TLS provider takes identity from `r.TLS`; no certificate URI header
is used. Authentication sees the original connection information. Trusted
proxy rules affect only the peer address, never certificate identity or local
connection checks. Request authentication failure returns a generic HTTP 403
and stops downstream middleware and handlers; invalid mTLS certificates are
rejected during the TLS handshake.

When constructing a gateway directly, pass compiled profiles with
`rest.WithSecurityProfiles(map[string]security.Profile{...})` alongside
`rest.Config{SecurityProfile: "gateway-tls"}`. The server runtime obtains
profiles from the optional `RESTSecurityProfiles() map[string]security.Profile`
method, implemented by `Snapshot` with a copy of its App-local map. Existing
runtime implementations without that method continue to work when no profile
is selected.

## 4. Security Profiles

Security follows a Provider -> Profile -> Material pipeline:

```go
type Provider interface {
    Type() string
    Compile(name string, raw map[string]any) (Profile, error)
}

type Profile interface {
    Name() string
    Type() string
    Build(spec BuildSpec) (Material, error)
}
```

`Material` includes TLS configuration and request/connection authenticators:

```go
type Material struct {
    Mode        Mode
    ClientTLS   *tls.Config
    ServerTLS   *tls.Config
    RequestAuth RequestAuthenticator
    ConnAuth    ConnAuthenticator
}
```

Security modes:

| Mode | Description |
| --- | --- |
| `insecure` | No encryption or authentication |
| `local` | Local-only security strategy |
| `tls` | TLS / optional mTLS |

## 5. Service Registry

```go
type Registry interface {
    Register(context.Context, Instance) error
    Deregister(context.Context, Instance) error
    Type() string
}
```

Applications register instances after startup and deregister during graceful shutdown. `multi_registry` can fan out register/deregister calls to multiple backends and may support fail-fast behavior.

## 6. Service Resolver

```go
type Resolver interface {
    AddWatch(serviceName string, client Client) error
    DelWatch(serviceName string, client Client) error
    Type() string
}
```

A resolver observes endpoint changes and updates client state through callbacks. Resolver watches are dynamic objects and are not registered in the Hub.

## 7. Balancer / Picker

```go
type Balancer interface {
    UpdateState(resolver.State)
    Close() error
    Type() string
}

type Picker interface {
    Next(RPCInfo) (PickResult, error)
}
```

The built-in round-robin balancer uses an atomic counter to select the next available endpoint. Balancer runtime state belongs to the client subsystem and does not enter the Hub.

## 8. RPC Client Call Path

```text
Business Call
  -> Client Interface
  -> Unary/Stream Client Interceptor Chain
  -> Balancer / Picker
  -> remoteClientManager
  -> transport.Client
```

The Hub only provides resolver providers, balancer providers, transport client providers, credential providers, and client interceptor providers.

## 9. Interceptors and Middleware

A chain extension point consists of three parts:

1. modules provide named providers;
2. configuration provides the final ordered name list or a template;
3. the subsystem resolves providers in order and builds the chain.

Execution order comes only from configuration, not module registration order, DAG order, `InitOrder()`, or map iteration.

```go
ints, err := module.ResolveOrdered[interceptor.UnaryServerInterceptorProvider](
    hub,
    capabilities.UnaryServerInterceptorSpec,
    resolved.OrderedExtensions.UnaryServer,
)
```

## 10. Observability

### 10.1 Logger

The logger system is split into handler builders, writer builders, and logger core. Built-in logger handler and writer capabilities are `NamedOne`; the runtime resolves the configured names through explicit capability bindings, never by taking the first candidate.


### Native Logs and ordered outputs

Logging configuration can describe destinations directly:

```yaml
yggdrasil:
  observability:
    logging:
      level: info
      outputs:
        - type: json
        - type: otel
          provider: otlp
    telemetry:
      tracer: otlp
      meter: otlp
      providers:
        otlp:
          endpoint: collector:4317
          resource:
            deployment.environment: production
```

Register the ecosystem OTLP module explicitly. An `otel` output selects one
`LoggerProviderSpec` builder; the provider module initializes before foundation
constructs the provider. Each App owns one selected native LoggerProvider.
Business code uses `Runtime.Logger()` and can retrieve `log.LoggerProvider` with
`Runtime.Lookup(&provider)` without changing the Runtime interface.

Outputs are ordered. `text` and `json` default to console; inline
`writer: {type: file, filename: ./logs/app.jsonl}` selects a rotating file.
`level` defaults to `info`; each output can override it. `add_source` and local
`add_trace` default to false. Native Logs always use Context for trace/span
correlation, including unsampled spans; they do not add duplicate trace strings.
An App supports at most one `otel` output and it must name its provider. Use the
Collector to distribute logs to multiple destinations. Keep only the `otel`
entry for OTLP-only operation, or omit it for local-only operation. Trace and
Metric export remain explicit selections; activating Logs does not select their
provider builders by availability.

Omitted `outputs` retains the legacy default handler and mode selection. An
explicit empty list is invalid. Mixing `outputs` with `handlers` or `writers`
is invalid. Legacy handler/writer configuration and public constructors remain
available. Compatibility conversion occurs during assembly, not on each log.

Global/output levels and `remote_level` can reload. Cached and derived loggers
share atomic level state; prepare validates, commit changes thresholds, and
rollback restores them. Output structure, source/trace options, writer settings
and OTLP connection settings require restart. Level reload does not reconstruct
writers, exporters, queues or providers.

A single destination returns its handler directly. Multiple destinations use
Go 1.26 `slog.NewMultiHandler`; local sinks execute synchronously and each pays
its own encoding/write costs. Native Logs use the official `otelslog` bridge
and the SDK batch queue (2048 records, 512 per batch, 1 second interval by
default). No framework queue, retry worker or JSON roundtrip is added. The
bounded queue counts records, not bytes; attribute sizes affect memory. The
pinned SDK drops oldest queued logs under saturation. Delivery/loss must be
measured with enqueue latency. SDK export errors use independent stderr
diagnostics in process-default mode so they cannot re-enter OTLP logging.

Stop terminates business producers before shutting down other telemetry,
then drains Logs and closes owned files. Failed initialization releases created
resources; repeated Stop does not close them again. Unselected OTLP creates no
exporter, queue or background worker.

### 10.2 Tracer / Meter

TracerProvider and MeterProvider builders are `NamedOne` capabilities selected by `yggdrasil.observability.telemetry.tracer` and `yggdrasil.observability.telemetry.meter`. Multiple available providers are fine; an unknown selected provider fails during planning or runtime preparation.

### 10.3 Stats Handler

Stats handler builders are `NamedOne` capabilities. Server and client runtime build handler chains from the configured telemetry stats settings.

### 10.4 Diagnostics

Governor should expose:

- topology order and layer;
- capability conflicts;
- reload state;
- restart-required;
- plan hash and spec diff;
- transport server info;
- registry / resolver / balancer status summary.

The governor listener binds `yggdrasil.admin.governor.bind`. When `bind` is unset it uses loopback. Non-loopback and wildcard binds require `governor.auth.token` or basic authentication; startup fails without it. The `/configs` route always returns a redacted copy, with sensitive key names, URL passwords, and `governor.redact_paths` entries replaced by `[REDACTED]`. `yggdrasil.admin.governor.host` is a deprecated alias for `bind` and takes lower precedence.

RPC and REST listeners keep the configured bind address. When their bind host is empty or a wildcard, the actual bound port is preserved and only the address published to registry is resolved to the primary routable IPv4 address. Set the transport's `advertise_address` when service discovery must publish a fixed host, port, proxy, or NAT address.

## 11. Custom Transport Module Example

```go
type MyTransportModule struct{}

func (m *MyTransportModule) Name() string { return "transport.my_protocol" }

func (m *MyTransportModule) Capabilities() []module.Capability {
    return []module.Capability{
        {
            Spec: capabilities.TransportServerProviderSpec, // NamedOne
            Name: "my_protocol",
            Value: transport.NewTransportServerProvider(
                "my_protocol",
                func(handle transport.MethodHandle) (transport.Server, error) {
                    return newMyServer(handle), nil
                },
            ),
        },
        {
            Spec: capabilities.TransportClientProviderSpec, // NamedOne
            Name: "my_protocol",
            Value: transport.NewTransportClientProvider(
                "my_protocol",
                func(ctx context.Context, service string, endpoint resolver.Endpoint, stats stats.Handler, onChange transport.OnStateChange) (transport.Client, error) {
                    return newMyClient(ctx, service, endpoint), nil
                },
            ),
        },
    }
}
```

Configuration:

```yaml
yggdrasil:
  server:
    transports:
      - "my_protocol"
  transports:
    my_protocol:
      server:
        address: ":9090"
```


## Metadata and Telemetry Ownership

`metadata.WithOutContext` retains its append semantics. Use
`metadata.OverrideOutContext(ctx, delta)` to replace matching keys with copied
values while retaining other business keys. An empty delta returns the original
context. OTel propagation injects only its delta, so business values are retained,
trace fields are replaced, and repeated injection does not duplicate values.
`FromInContext` and `FromOutContext` still return isolated copies.

Foundation binds App-local logging, tracer/meter providers, propagators, and stats
before connectivity constructs transport providers. User-supplied providers with
built-in names retain their own behavior. A framework NoOp stats handler omits the
gRPC bridge; a custom handler is always preserved. OTel method caches are bounded
to 1,024 entries per handler, with ordinary decoding and metric recording beyond
the limit. Nonstandard status codes retain their numeric value.

REST outgoing header/trailer allowlists and HTTP metadata prefixes match header
names without case sensitivity. JSONPb Marshal writes protobuf messages directly;
Unmarshal retains first-value decoding, trailing-data behavior, and `io.EOF` for
whitespace-only input. MIME fast paths accept complete known forms; other values
still use MIME parsing. Invalid forced template versions report
`ErrTemplateVersionNotFound` instead of silently selecting an empty template.

## Composing data planes

Choose the control-to-data-plane path from the capabilities the governance owner provides:

- When a governance vendor provides a complete control plane and a capable native data-plane SDK, use the vendor module directly. Polaris discovery, routing, quota and circuit breaking do not require xDS or an ADS connection.
- When Yggdrasil must execute policies in its own request path, use xDS as the standardized control-plane-to-application resource protocol. A control-plane-specific adapter may translate the source model into xDS resources, then let the Yggdrasil xDS resolver, balancer and interceptors execute them.
- Keep these paths independent by service, stage and scope. Do not install two owners for the same logical check. Assembly validates duplicate outbound quota or service-breaker ownership; a mixed configuration can use Polaris discovery with xDS quota, or xDS discovery with Polaris SDK quota.

Core owns the logical RPC and Attempt lifecycle, cancellation cleanup, transport result classification and exactly-once completion. Modules keep their native policy algorithms and result mapping. A picker decision such as weighted-cluster selection is retained across transport attempts for one logical RPC; each accepted endpoint pick still releases its own resources once.

`yggdrasil.admin.governor.expose_governance` enables the read-only `GET /governance/v1/status` endpoint and requires governor authentication, including on loopback. xDS diagnostics distinguish ADS connection state, received/accepted response versions, active resources and observed rule decisions. Polaris diagnostics report SDK call outcomes; a rule version is `unknown` unless the SDK exposes one. These observations establish receipt, activation and execution separately.

Compatibility is measured at the boundaries, not inferred from successful parsing: grpc-go v1.83.2 transport differential tests, captured Istio 1.32.1 LDS/RDS/CDS/EDS resources, and Polaris Standalone v1.18.1 with polaris-go v1.8.0 for native-only and both mixed discovery directions. The current xDS listener path fails closed on transport sockets, including Istio `ISTIO_MUTUAL`/`STRICT` mTLS, until certificate-provider mapping and rotation are implemented. It does not silently downgrade those resources to plaintext.

A control-plane adapter should be versioned, validate references and semantic support before publishing, and leave the previous snapshot active when translation fails. Global quotas must not be translated into per-process limits. A runnable reference adapter is an example contract, not a production universal converter.

Modules provide registries, resolvers, balancers, interceptors and REST middleware. Use unary interceptors for service policies. The balancer owns instance policies and the candidate set. Each pick completes once. If a connection becomes unavailable or a call aborts, the client invokes an optional `Cancel()` to release resources.
