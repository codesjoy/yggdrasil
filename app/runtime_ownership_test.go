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

package app

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/codesjoy/yggdrasil/v3/internal/settings"
	xotel "github.com/codesjoy/yggdrasil/v3/observability/otel"
)

func TestRuntimeProviderReuseKeepsShutdownOwnership(t *testing.T) {
	var tracerShutdowns, meterShutdowns int32
	tp := &shutdownTracerProvider{
		TracerProvider: tracenoop.NewTracerProvider(),
		shutdowns:      &tracerShutdowns,
	}
	mp := &shutdownMeterProvider{
		MeterProvider: metricnoop.NewMeterProvider(),
		shutdowns:     &meterShutdowns,
	}
	build := func() *Snapshot {
		return &Snapshot{
			Resolved: settings.Resolved{
				Telemetry: settings.Telemetry{Tracer: "same", Meter: "same"},
			},
			Logger: bootstrapRuntimeLogger,
			TracerProviderBuilders: map[string]xotel.TracerProviderBuilder{
				"same": func(string) trace.TracerProvider { return tp },
			},
			MeterProviderBuilders: map[string]xotel.MeterProviderBuilder{
				"same": func(string) metric.MeterProvider { return mp },
			},
		}
	}
	a := &App{}
	require.NoError(t, a.applyRuntimeAdapters(build()))
	for range 3 {
		candidate := build()
		require.NoError(t, a.applyRuntimeAdapters(candidate))
		require.Same(t, tp, candidate.TracerProvider)
		require.Same(t, mp, candidate.MeterProvider)
	}
	prepared, err := a.prepareRuntimeAdapters(build())
	require.NoError(t, err)
	require.NoError(t, a.activateRuntimeAdapters(prepared))
	require.NoError(t, a.rollbackRuntimeAdapters(prepared))
	require.NoError(t, a.finalizeRuntimeAdapters(prepared))
	require.Zero(t, atomic.LoadInt32(&tracerShutdowns))
	require.Zero(t, atomic.LoadInt32(&meterShutdowns))
	require.NoError(t, a.shutdownRuntimeAdapters(context.Background()))
	require.NoError(t, a.shutdownRuntimeAdapters(context.Background()))
	require.Equal(t, int32(1), atomic.LoadInt32(&tracerShutdowns))
	require.Equal(t, int32(1), atomic.LoadInt32(&meterShutdowns))
}

func TestShutdownRollsBackPendingAdaptersBeforeTakingOwnership(t *testing.T) {
	a := &App{}
	var oldClosed, candidateClosed atomic.Int32
	old := &Snapshot{}
	a.setRuntimeSnapshot(old)
	a.tracerShutdown = func(context.Context) error { oldClosed.Add(1); return nil }
	prepared := &preparedRuntimeAdapters{
		snapshot:       &Snapshot{},
		tracerShutdown: func(context.Context) error { candidateClosed.Add(1); return nil },
	}
	require.NoError(t, a.activateRuntimeAdapters(prepared))
	a.stageRuntimeAdapters(prepared)
	require.NoError(t, a.shutdownRuntimeAdapters(context.Background()))
	require.NoError(t, a.shutdownRuntimeAdapters(context.Background()))
	require.Equal(t, int32(1), oldClosed.Load())
	require.Equal(t, int32(1), candidateClosed.Load())
	require.Same(t, old, a.currentRuntimeSnapshot())
}
