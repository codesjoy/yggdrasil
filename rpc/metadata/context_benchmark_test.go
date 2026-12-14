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

package metadata

import (
	"context"
	"testing"
)

func BenchmarkEmptyMetadataAccess(b *testing.B) {
	ctx := context.Background()
	streamCtx := WithStreamContext(ctx)

	benchmarks := []struct {
		name string
		get  func(context.Context) (MD, bool)
		ctx  context.Context
	}{
		{name: "in", get: FromInContext, ctx: ctx},
		{name: "out", get: FromOutContext, ctx: ctx},
		{name: "header", get: FromHeaderCtx, ctx: streamCtx},
		{name: "trailer", get: FromTrailerCtx, ctx: streamCtx},
	}
	for _, benchmark := range benchmarks {
		b.Run(benchmark.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				if _, ok := benchmark.get(benchmark.ctx); ok {
					b.Fatal("empty metadata unexpectedly present")
				}
			}
		})
	}
}
