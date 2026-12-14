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
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

func BenchmarkTraceHandler(b *testing.B) {
	ctx := trace.ContextWithSpanContext(
		context.Background(),
		trace.NewSpanContext(
			trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}},
		),
	)
	h := wrapTraceHandler(slog.NewJSONHandler(io.Discard, nil), true)
	for _, n := range []int{0, 3, 10} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			r := slog.NewRecord(time.Now(), slog.LevelInfo, "message", 0)
			for i := range n {
				r.AddAttrs(slog.Int("value", i))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if err := h.Handle(ctx, r); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
