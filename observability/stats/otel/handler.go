// Copyright 2022 The codesjoy Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package otel

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.24.0"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/code"

	"github.com/codesjoy/yggdrasil/v3/observability/stats"
	"github.com/codesjoy/yggdrasil/v3/rpc/status"
)

type rpcContextKey struct{}

type rpcContext struct {
	messagesReceived int64
	messagesSent     int64
	requests         int64
	responses        int64
	metricAttrs      []attribute.KeyValue
	span             trace.Span
	method           *methodEntry
}

var (
	messageTransportSizeKey = attribute.Key("message.transport_size")
	messageDataSizeKey      = attribute.Key("message.data_size")
	peerEndpointKey         = attribute.Key("peer_endpoint")
	protocolKey             = attribute.Key("protocol")
	codeKey                 = attribute.Key("rpc.status_code")
)

type handler struct {
	cfg                *Config
	tracer             trace.Tracer
	rpcDuration        metric.Float64Histogram
	rpcRequestSize     metric.Int64Histogram
	rpcResponseSize    metric.Int64Histogram
	rpcRequestsPerRPC  metric.Int64Histogram
	rpcResponsesPerRPC metric.Int64Histogram
	propagator         propagation.TextMapPropagator

	server  bool
	methods *methodCache
}

func newHandler(isSvr bool) handler {
	cfg := getCfg()
	return newHandlerWithConfig(cfg, isSvr)
}

func newSvrHandler() *handler {
	h := newHandler(true)
	return &h
}

func newCliHandler() *handler {
	h := newHandler(false)
	return &h
}

func newHandlerWithConfig(cfg *Config, isSvr bool) handler {
	return newHandlerWithRuntime(cfg, isSvr, HandlerRuntime{})
}

func newHandlerWithRuntime(cfg *Config, isSvr bool, runtime HandlerRuntime) handler {
	if cfg == nil {
		cfg = &Config{}
	}
	tracerProvider := runtime.TracerProvider
	if tracerProvider == nil {
		tracerProvider = otel.GetTracerProvider()
	}
	meterProvider := runtime.MeterProvider
	if meterProvider == nil {
		meterProvider = otel.GetMeterProvider()
	}
	propagator := runtime.Propagator
	if propagator == nil {
		propagator = otel.GetTextMapPropagator()
	}
	tracer := tracerProvider.Tracer(
		"github.com/codesjoy/yggdrasil/v3",
		trace.WithInstrumentationVersion("yggdrasil"),
	)
	h := handler{
		cfg:        cfg,
		tracer:     tracer,
		propagator: propagator,
		server:     isSvr,
		methods:    &methodCache{},
	}
	meter := meterProvider.Meter("github.com/codesjoy/yggdrasil/v3",
		metric.WithInstrumentationVersion("yggdrasil"),
		metric.WithSchemaURL(semconv.SchemaURL),
	)

	if cfg.EnableMetrics {
		var role string
		if isSvr {
			role = "server"
		} else {
			role = "client"
		}
		var err error
		h.rpcDuration, err = meter.Float64Histogram("rpc."+role+".duration",
			metric.WithDescription("Measures the duration of inbound RPC."),
			metric.WithUnit("ms"))
		if err != nil {
			otel.Handle(err)
			if h.rpcDuration == nil {
				h.rpcDuration = noop.Float64Histogram{}
			}
		}

		h.rpcRequestSize, err = meter.Int64Histogram("rpc."+role+".request.size",
			metric.WithDescription("Measures size of RPC request messages (uncompressed)."),
			metric.WithUnit("By"))
		if err != nil {
			otel.Handle(err)
			if h.rpcRequestSize == nil {
				h.rpcRequestSize = noop.Int64Histogram{}
			}
		}

		h.rpcResponseSize, err = meter.Int64Histogram("rpc."+role+".response.size",
			metric.WithDescription("Measures size of RPC response messages (uncompressed)."),
			metric.WithUnit("By"))
		if err != nil {
			otel.Handle(err)
			if h.rpcResponseSize == nil {
				h.rpcResponseSize = noop.Int64Histogram{}
			}
		}

		h.rpcRequestsPerRPC, err = meter.Int64Histogram(
			"rpc."+role+".requests_per_rpc",
			metric.WithDescription(
				"Measures the number of request messages per RPC. Should be 1 for all non-streaming RPCs.",
			),
			metric.WithUnit("{count}"),
		)
		if err != nil {
			otel.Handle(err)
			if h.rpcRequestsPerRPC == nil {
				h.rpcRequestsPerRPC = noop.Int64Histogram{}
			}
		}

		h.rpcResponsesPerRPC, err = meter.Int64Histogram(
			"rpc."+role+".responses_per_rpc",
			metric.WithDescription(
				"Measures the number of response messages per RPC. Should be 1 for all non-streaming RPCs.",
			),
			metric.WithUnit("{count}"),
		)
		if err != nil {
			otel.Handle(err)
			if h.rpcResponsesPerRPC == nil {
				h.rpcResponsesPerRPC = noop.Int64Histogram{}
			}
		}
	}

	return h
}

func newSvrHandlerWithConfig(cfg *Config) stats.Handler {
	return newSvrHandlerWithRuntime(cfg, HandlerRuntime{})
}

func newCliHandlerWithConfig(cfg *Config) stats.Handler {
	return newCliHandlerWithRuntime(cfg, HandlerRuntime{})
}

func newSvrHandlerWithRuntime(cfg *Config, runtime HandlerRuntime) stats.Handler {
	h := newHandlerWithRuntime(cfg, true, runtime)
	return &h
}

func newCliHandlerWithRuntime(cfg *Config, runtime HandlerRuntime) stats.Handler {
	h := newHandlerWithRuntime(cfg, false, runtime)
	return &h
}

// TagRPC attaches the framework span and telemetry context to one RPC.
func (h *handler) TagRPC(ctx context.Context, info stats.RPCTagInfo) context.Context {
	if h.server {
		ctx = extract(ctx, h.propagator)
	}
	entry := h.method(info.GetFullMethod())
	var span trace.Span
	ctx, span = h.tracer.Start(ctx, entry.name, entry.startView...)
	ctx = context.WithValue(
		ctx,
		rpcContextKey{},
		&rpcContext{metricAttrs: entry.attrsView, span: span, method: entry},
	)
	if h.server {
		return ctx
	}
	return inject(ctx, h.propagator)
}

// HandleRPC processes one RPC stats event.
func (h *handler) HandleRPC(ctx context.Context, rs stats.RPCStats) {
	h.handleRPC(ctx, rs, h.server)
}

// TagChannel returns the context unchanged for channel stats.
func (*handler) TagChannel(ctx context.Context, _ stats.ChanTagInfo) context.Context {
	return ctx
}

// HandleChannel is a no-op for unsupported channel stats.
func (*handler) HandleChannel(context.Context, stats.ChanStats) {}

func (h *handler) handleRPC(ctx context.Context, rs stats.RPCStats, isServer bool) {
	span := trace.SpanFromContext(ctx)
	rctx, _ := ctx.Value(rpcContextKey{}).(*rpcContext)
	var attrs []attribute.KeyValue
	var payloadOptions []metric.RecordOption
	if rctx != nil {
		if rctx.span != nil {
			span = rctx.span
		}
		attrs = rctx.metricAttrs
		if rctx.method != nil {
			payloadOptions = rctx.method.payloadView
		} else {
			payloadOptions = []metric.RecordOption{metric.WithAttributes(attrs...)}
		}
	}
	var messageID int64
	switch rs := rs.(type) {
	case stats.RPCBegin:
	case stats.RPCInPayload:
		if rctx != nil {
			messageID = atomic.AddInt64(&rctx.messagesReceived, 1)
			if rs.IsClient() {
				atomic.AddInt64(&rctx.responses, 1)
				if h.cfg.EnableMetrics && h.rpcResponseSize != nil {
					h.rpcResponseSize.Record(
						ctx,
						int64(rs.GetTransportSize()),
						payloadOptions...,
					)
				}
			} else {
				atomic.AddInt64(&rctx.requests, 1)
				if h.cfg.EnableMetrics && h.rpcRequestSize != nil {
					h.rpcRequestSize.Record(
						ctx,
						int64(rs.GetTransportSize()),
						payloadOptions...,
					)
				}
			}
		}

		if h.cfg.ReceivedEvent && span.IsRecording() {
			span.AddEvent("message",
				trace.WithAttributes(
					semconv.MessageTypeReceived,
					semconv.MessageIDKey.Int64(messageID),
					messageTransportSizeKey.Int(rs.GetTransportSize()),
					messageDataSizeKey.Int(len(rs.GetData())),
				),
			)
		}
	case stats.RPCOutPayload:
		if rctx != nil {
			messageID = atomic.AddInt64(&rctx.messagesSent, 1)
			if rs.IsClient() {
				atomic.AddInt64(&rctx.requests, 1)
				if h.cfg.EnableMetrics && h.rpcRequestSize != nil {
					h.rpcRequestSize.Record(
						ctx,
						int64(rs.GetTransportSize()),
						payloadOptions...,
					)
				}
			} else {
				atomic.AddInt64(&rctx.responses, 1)
				if h.cfg.EnableMetrics && h.rpcResponseSize != nil {
					h.rpcResponseSize.Record(
						ctx,
						int64(rs.GetTransportSize()),
						payloadOptions...,
					)
				}
			}
		}

		if h.cfg.SentEvent && span.IsRecording() {
			span.AddEvent("message",
				trace.WithAttributes(
					semconv.MessageTypeSent,
					semconv.MessageIDKey.Int64(messageID),
					protocolKey.String(rs.GetProtocol()),
					messageTransportSizeKey.Int(rs.GetTransportSize()),
					messageDataSizeKey.Int(len(rs.GetData())),
				),
			)
		}
	case stats.RPCOutTrailer:
	case stats.RPCOutHeader:
		span.SetAttributes(protocolKey.String(rs.GetProtocol()))
		span.SetAttributes(peerEndpointKey.String(rs.GetRemoteEndpoint()))
	case stats.RPCEnd:
		var rpcStatusAttr attribute.KeyValue

		if rs.Error() != nil {
			s := status.FromError(rs.Error())
			if isServer {
				statusCode, msg := serverStatus(s)
				span.SetStatus(statusCode, msg)
			} else {
				span.SetStatus(codes.Error, s.Message())
			}
			rpcStatusAttr = codeKey.Int(int(s.Code()))
		} else {
			rpcStatusAttr = codeKey.Int(int(code.Code_OK))
		}
		span.SetAttributes(rpcStatusAttr)
		span.End()

		statusCode := rpcStatusAttr.Value.AsInt64()
		var endOptions []metric.RecordOption
		if h.cfg.EnableMetrics {
			if rctx != nil && rctx.method != nil {
				endOptions = rctx.method.endOptions(statusCode)
			}
			if len(endOptions) == 0 {
				endAttrs := make([]attribute.KeyValue, 0, len(attrs)+1)
				endAttrs = append(endAttrs, attrs...)
				endAttrs = append(endAttrs, rpcStatusAttr)
				endOptions = []metric.RecordOption{metric.WithAttributes(endAttrs...)}
			}
		}

		// Use floating point division here for higher precision (instead of Millisecond method).
		elapsedTime := float64(rs.GetEndTime().Sub(rs.GetBeginTime())) / float64(time.Millisecond)

		if h.cfg.EnableMetrics && h.rpcDuration != nil {
			h.rpcDuration.Record(ctx, elapsedTime, endOptions...)
		}
		if h.cfg.EnableMetrics && rctx != nil {
			if h.rpcRequestsPerRPC != nil {
				h.rpcRequestsPerRPC.Record(
					ctx,
					atomic.LoadInt64(&rctx.requests),
					endOptions...,
				)
			}
			if h.rpcResponsesPerRPC != nil {
				h.rpcResponsesPerRPC.Record(
					ctx,
					atomic.LoadInt64(&rctx.responses),
					endOptions...,
				)
			}
		}
	default:
		return
	}
}

func serverStatus(st *status.Status) (codes.Code, string) {
	switch st.Code() {
	case code.Code_UNKNOWN,
		code.Code_INTERNAL,
		code.Code_DEADLINE_EXCEEDED,
		code.Code_UNIMPLEMENTED,
		code.Code_UNAVAILABLE,
		code.Code_DATA_LOSS:
		return codes.Error, st.Message()
	default:
		return codes.Unset, ""
	}
}

const methodCacheLimit = 4096

const methodCacheInitialCapacity = 8

type methodCache struct {
	mu       sync.RWMutex
	firstKey string
	first    *methodEntry
	entries  map[string]*methodEntry
}

type methodEntry struct {
	name        string
	attrs       [3]attribute.KeyValue
	attrsView   []attribute.KeyValue
	start       [2]trace.SpanStartOption
	startView   []trace.SpanStartOption
	payload     [1]metric.RecordOption
	payloadView []metric.RecordOption
	end         [17]lazyRecordOptions
	cacheable   bool
	metrics     bool
}

type lazyRecordOptions struct {
	once   sync.Once
	ready  atomic.Bool
	values []metric.RecordOption
}

func (e *methodEntry) endOptions(status int64) []metric.RecordOption {
	if e == nil || !e.cacheable || !e.metrics || status < 0 || status >= int64(len(e.end)) {
		return nil
	}
	slot := &e.end[status]
	if slot.ready.Load() {
		return slot.values
	}
	slot.once.Do(func() {
		endAttrs := make([]attribute.KeyValue, len(e.attrsView)+1)
		copy(endAttrs, e.attrsView)
		endAttrs[len(e.attrsView)] = codeKey.Int(int(status))
		slot.values = []metric.RecordOption{metric.WithAttributes(endAttrs...)}
		slot.ready.Store(true)
	})
	return slot.values
}

func (h *handler) method(fullMethod string) *methodEntry {
	cache := h.methods
	cache.mu.RLock()
	if cache.first != nil && cache.firstKey == fullMethod {
		entry := cache.first
		cache.mu.RUnlock()
		return entry
	}
	if cache.entries != nil {
		if entry := cache.entries[fullMethod]; entry != nil {
			cache.mu.RUnlock()
			return entry
		}
	}
	cache.mu.RUnlock()

	entry := &methodEntry{
		cacheable: h.cfg.EnableMetrics,
		metrics:   h.cfg.EnableMetrics,
	}
	entry.name, entry.attrsView = parseFullMethodForEntry(fullMethod, entry.attrs[:])
	entry.attrsView[len(entry.attrsView)-1] = semconv.RPCSystemKey.String("yggdrasil")
	kind := trace.SpanKindClient
	if h.server {
		kind = trace.SpanKindServer
	}
	entry.startView = entry.start[:]
	entry.startView[0] = trace.WithSpanKind(kind)
	entry.startView[1] = trace.WithAttributes(entry.attrsView...)
	entry.payloadView = entry.payload[:]
	entry.payloadView[0] = metric.WithAttributes(entry.attrsView...)

	cache.mu.Lock()
	stored := false
	reused := false
	switch {
	case cache.first == nil:
		cache.firstKey = fullMethod
		cache.first = entry
		stored = true
	case cache.firstKey == fullMethod:
		entry = cache.first
		reused = true
	default:
		if cache.entries == nil {
			cache.entries = make(map[string]*methodEntry, methodCacheInitialCapacity)
			cache.entries[cache.firstKey] = cache.first
		}
		if previous := cache.entries[fullMethod]; previous != nil {
			entry = previous
			reused = true
		} else if len(cache.entries) < methodCacheLimit {
			cache.entries[fullMethod] = entry
			stored = true
		}
	}
	cache.mu.Unlock()
	if !stored && !reused {
		entry.cacheable = false
	}
	return entry
}

func parseFullMethodForEntry(
	fullMethod string,
	attrs []attribute.KeyValue,
) (string, []attribute.KeyValue) {
	name, count := parseFullMethodInto(fullMethod, attrs)
	return name, attrs[:count+1]
}
