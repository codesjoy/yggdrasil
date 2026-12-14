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
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.24.0"

	xtrace "github.com/codesjoy/yggdrasil/v3/observability/otel"
	"github.com/codesjoy/yggdrasil/v3/rpc/metadata"
)

func parseFullMethod(fullMethod string) (string, []attribute.KeyValue) {
	var attrs [2]attribute.KeyValue
	name, count := parseFullMethodInto(fullMethod, attrs[:])
	if count == 0 {
		return name, nil
	}
	return name, attrs[:count]
}

func parseFullMethodInto(fullMethod string, attrs []attribute.KeyValue) (string, int) {
	if !strings.HasPrefix(fullMethod, "/") {
		// Invalid format, does not follow `/package.service/method`.
		return fullMethod, 0
	}
	name := fullMethod[1:]
	pos := strings.LastIndex(name, "/")
	if pos < 0 {
		// Invalid format, does not follow `/package.service/method`.
		return name, 0
	}
	service, method := name[:pos], name[pos+1:]

	count := 0
	if service != "" {
		attrs[count] = semconv.RPCService(service)
		count++
	}
	if method != "" {
		attrs[count] = semconv.RPCMethod(method)
		count++
	}
	return name, count
}

func inject(ctx context.Context, propagators propagation.TextMapPropagator) context.Context {
	md := make(metadata.MD)
	propagators.Inject(ctx, xtrace.NewMetadataReaderWriter(&md))
	return metadata.OverrideOutContext(ctx, md)
}

func extract(ctx context.Context, propagators propagation.TextMapPropagator) context.Context {
	md, _ := metadata.FromInContext(ctx)
	return propagators.Extract(ctx, xtrace.NewMetadataReaderWriter(&md))
}
