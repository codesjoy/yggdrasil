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
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/genproto/googleapis/rpc/code"

	"github.com/codesjoy/yggdrasil/v3/observability/stats"
	"github.com/codesjoy/yggdrasil/v3/rpc/status"
)

type attributeHistogram struct {
	noop.Float64Histogram
	codes []int64
}

func (h *attributeHistogram) Record(_ context.Context, _ float64, opts ...metric.RecordOption) {
	cfg := metric.NewRecordConfig(opts)
	attrs := cfg.Attributes()
	value, _ := attrs.Value(codeKey)
	h.codes = append(h.codes, value.AsInt64())
}

func TestMethodCacheBoundAndConcurrentReuse(t *testing.T) {
	h := newHandlerWithRuntime(
		&Config{},
		false,
		HandlerRuntime{
			TracerProvider: tracenoop.NewTracerProvider(),
			MeterProvider:  noop.NewMeterProvider(),
		},
	)
	first := h.method("/svc/Call")
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h.method("/svc/Call") != first {
				t.Error("method entry was not reused")
			}
		}()
	}
	wg.Wait()
	for i := range methodCacheLimit + 12 {
		h.method(fmt.Sprintf("/svc/Method%d", i))
	}
	require.Len(t, h.methods.entries, methodCacheLimit)
	require.NotSame(t, h.method("/overflow/Call"), h.method("/overflow/Call"))
	ctx := h.TagRPC(context.Background(), &stats.RPCTagInfoBase{FullMethod: "/overflow/Call"})
	require.NotNil(t, ctx.Value(rpcContextKey{}))
}

func TestMethodEndOptionsAreLazyAndConcurrent(t *testing.T) {
	h := newHandlerWithRuntime(
		&Config{EnableMetrics: true},
		false,
		HandlerRuntime{
			TracerProvider: tracenoop.NewTracerProvider(),
			MeterProvider:  noop.NewMeterProvider(),
		},
	)
	entry := h.method("/svc/Call")
	for index := range entry.end {
		require.Empty(t, entry.end[index].values)
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for code := range entry.end {
				if len(entry.endOptions(int64(code))) == 0 {
					t.Errorf("end options for code %d were empty", code)
				}
			}
		})
	}
	wg.Wait()

	for index := range entry.end {
		require.NotEmpty(t, entry.end[index].values)
	}
	require.Equal(t, entry.end[0].values, entry.endOptions(0))
}

func TestEndMetricsPreserveNonstandardStatusCodes(t *testing.T) {
	h := newHandlerWithRuntime(
		&Config{EnableMetrics: true},
		false,
		HandlerRuntime{
			TracerProvider: tracenoop.NewTracerProvider(),
			MeterProvider:  noop.NewMeterProvider(),
		},
	)
	histogram := &attributeHistogram{}
	h.rpcDuration = histogram
	for _, value := range []int32{-9, 0, 16, 500} {
		ctx := h.TagRPC(context.Background(), &stats.RPCTagInfoBase{FullMethod: "/svc/Call"})
		h.HandleRPC(
			ctx,
			&stats.RPCEndBase{Client: true, Err: status.New(code.Code(value), "synthetic").Err()},
		)
	}
	require.Equal(t, []int64{-9, 0, 16, 500}, histogram.codes)
}
