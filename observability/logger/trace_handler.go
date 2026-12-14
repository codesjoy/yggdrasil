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

package logger

import (
	"context"
	"encoding/hex"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

type traceHandler struct {
	base slog.Handler
}

func wrapTraceHandler(base slog.Handler, addTrace bool) slog.Handler {
	if !addTrace {
		return base
	}
	return &traceHandler{base: base}
}

func (h *traceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.base.Enabled(ctx, level)
}

func (h *traceHandler) Handle(ctx context.Context, r slog.Record) error {
	spanCtx := trace.SpanFromContext(ctx).SpanContext()
	if !spanCtx.IsValid() {
		return h.base.Handle(ctx, r)
	}

	var ids [48]byte
	traceID, spanID := spanCtx.TraceID(), spanCtx.SpanID()
	hex.Encode(ids[:32], traceID[:])
	hex.Encode(ids[32:], spanID[:])
	encoded := string(ids[:])
	var local [16]slog.Attr
	attrs := local[:0]
	if r.NumAttrs()+2 > len(local) {
		attrs = make([]slog.Attr, 0, r.NumAttrs()+2)
	}
	attrs = append(
		attrs,
		slog.String("trace_id", encoded[:32]),
		slog.String("span_id", encoded[32:]),
	)
	r.Attrs(func(attr slog.Attr) bool { attrs = append(attrs, attr); return true })
	clone := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	clone.AddAttrs(attrs...)
	return h.base.Handle(ctx, clone)
}

func (h *traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceHandler{base: h.base.WithAttrs(attrs)}
}

func (h *traceHandler) WithGroup(name string) slog.Handler {
	return &traceHandler{base: h.base.WithGroup(name)}
}
