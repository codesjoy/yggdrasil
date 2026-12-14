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
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/codesjoy/yggdrasil/v3/rpc/metadata"
)

// TestParseFullMethod tests parseFullMethod function
func TestParseFullMethod(t *testing.T) {
	t.Run("valid full method", func(t *testing.T) {
		tests := []struct {
			name         string
			fullMethod   string
			expectedName string
			expectAttrs  bool
		}{
			{
				name:         "standard gRPC method",
				fullMethod:   "/package.service/method",
				expectedName: "package.service/method",
				expectAttrs:  true,
			},
			{
				name:         "simple service method",
				fullMethod:   "/myservice/mymethod",
				expectedName: "myservice/mymethod",
				expectAttrs:  true,
			},
			{
				name:         "deeply nested package",
				fullMethod:   "/com.example.package.service/method",
				expectedName: "com.example.package.service/method",
				expectAttrs:  true,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				name, attrs := parseFullMethod(tt.fullMethod)
				assert.Equal(t, tt.expectedName, name)
				if tt.expectAttrs {
					assert.NotNil(t, attrs)
					assert.NotEmpty(t, attrs, "should have attributes")
				}
			})
		}
	})

	t.Run("invalid full method format", func(t *testing.T) {
		tests := []struct {
			name            string
			fullMethod      string
			expectEmptyName bool
		}{
			{
				name:            "missing leading slash",
				fullMethod:      "package.service/method",
				expectEmptyName: false,
			},
			{
				name:            "missing service part",
				fullMethod:      "/method",
				expectEmptyName: false,
			},
			{
				name:            "only slash",
				fullMethod:      "/",
				expectEmptyName: true,
			},
			{
				name:            "empty string",
				fullMethod:      "",
				expectEmptyName: true,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				name, attrs := parseFullMethod(tt.fullMethod)
				// For invalid format, returns the original or modified string
				if tt.expectEmptyName {
					assert.Empty(t, name)
				} else {
					assert.NotEmpty(t, name)
				}
				assert.Nil(t, attrs, "should not have attributes for invalid format")
			})
		}
	})
}

// TestInject tests inject function
func TestInject(t *testing.T) {
	t.Run("inject propagator into context", func(t *testing.T) {
		ctx := context.Background()
		propagators := propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{},
			propagation.Baggage{},
		)

		result := inject(ctx, propagators)

		assert.NotNil(t, result)

		// Verify metadata is set in out context
		md, ok := metadata.FromOutContext(result)
		assert.Equal(t, trace.SpanContextFromContext(ctx).IsValid(), ok)
		if ok {
			assert.NotNil(t, md)
		} else {
			assert.Nil(t, md)
		}
	})

	t.Run("inject with existing metadata", func(t *testing.T) {
		existingMD := metadata.MD{"existing-key": []string{"existing-value"}}
		ctx := metadata.WithOutContext(context.Background(), existingMD)

		propagators := propagation.TraceContext{}

		result := inject(ctx, propagators)

		assert.NotNil(t, result)

		md, ok := metadata.FromOutContext(result)
		assert.True(t, ok)
		assert.NotNil(t, md)
	})
}

// TestExtract tests extract function
func TestExtract(t *testing.T) {
	t.Run("extract from context with metadata", func(t *testing.T) {
		// Set up propagator
		propagators := propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{},
		)

		// Create carrier with trace context
		carrier := propagation.MapCarrier{
			"traceparent": "00-12345678901234567890123456789012-1234567890123456-01",
		}

		// Convert to metadata
		md := make(metadata.MD)
		for k, v := range carrier {
			md[k] = []string{v}
		}

		ctx := metadata.WithInContext(context.Background(), md)

		result := extract(ctx, propagators)

		assert.NotNil(t, result)
	})

	t.Run("extract from context without metadata", func(t *testing.T) {
		ctx := context.Background()
		propagators := propagation.TraceContext{}

		result := extract(ctx, propagators)

		assert.NotNil(t, result)
	})
}

// TestParseFullMethodAttributes tests parseFullMethod attributes
func TestParseFullMethodAttributes(t *testing.T) {
	t.Run("attributes contain service and method", func(t *testing.T) {
		_, attrs := parseFullMethod("/test.service/TestMethod")

		assert.NotNil(t, attrs)
		assert.GreaterOrEqual(t, len(attrs), 2)

		// Check for expected attribute keys
		attrMap := make(map[string]string)
		for _, attr := range attrs {
			attrMap[string(attr.Key)] = attr.Value.AsString()
		}

		// Verify service and method are set
		assert.Contains(t, attrMap, "rpc.service")
		assert.Equal(t, "test.service", attrMap["rpc.service"])

		assert.Contains(t, attrMap, "rpc.method")
		assert.Equal(t, "TestMethod", attrMap["rpc.method"])
	})

	t.Run("single component method", func(t *testing.T) {
		_, attrs := parseFullMethod("/service")

		assert.Nil(t, attrs, "single component should not have attributes")
	})
}

func TestInject_WithActiveSpan(t *testing.T) {
	propagators := propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)

	tracer := otel.Tracer("test")
	ctx, span := tracer.Start(context.Background(), "test-span")
	defer span.End()

	result := inject(ctx, propagators)
	assert.NotNil(t, result)

	md, ok := metadata.FromOutContext(result)
	assert.Equal(t, trace.SpanContextFromContext(ctx).IsValid(), ok)
	if ok {
		assert.NotNil(t, md)
	} else {
		assert.Nil(t, md)
	}

	// Verify the span object is not nil (non-recording spans are still valid objects)
	assert.NotNil(t, span)
}

func TestExtract_WithValidTraceContext(t *testing.T) {
	propagators := propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
	)

	// First, inject a real trace context
	tracer := otel.Tracer("test")
	ctx, span := tracer.Start(context.Background(), "test-span")
	defer span.End()

	// Inject into metadata
	result := inject(ctx, propagators)
	md, _ := metadata.FromOutContext(result)

	// Now extract from that metadata
	ctx2 := metadata.WithInContext(context.Background(), md)
	extracted := extract(ctx2, propagators)
	assert.NotNil(t, extracted)

	// Verify the span context was extracted
	extractedSpanCtx := trace.SpanContextFromContext(extracted)
	originalSpanCtx := trace.SpanContextFromContext(ctx)
	assert.Equal(t, originalSpanCtx.TraceID(), extractedSpanCtx.TraceID())
}

func TestInjectOverridesTraceWithoutDuplicatingBusinessMetadata(t *testing.T) {
	original := metadata.Pairs("business", "value", "traceparent", "stale")
	ctx := metadata.WithOutContext(context.Background(), original)
	sc := trace.NewSpanContext(
		trace.SpanContextConfig{
			TraceID:    trace.TraceID{1},
			SpanID:     trace.SpanID{2},
			TraceFlags: trace.FlagsSampled,
		},
	)
	ctx = trace.ContextWithSpanContext(ctx, sc)
	for range 3 {
		ctx = inject(ctx, propagation.TraceContext{})
	}
	md, _ := metadata.FromOutContext(ctx)
	assert.Equal(t, []string{"value"}, md.Get("business"))
	assert.Len(t, md.Get("traceparent"), 1)
	assert.NotEqual(t, "stale", md.Get("traceparent")[0])
	assert.Equal(t, []string{"stale"}, original.Get("traceparent"))
}
