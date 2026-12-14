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

package interceptor

import (
	"context"
	"strconv"
	"testing"

	"github.com/codesjoy/yggdrasil/v3/rpc/stream"
)

func BenchmarkInterceptorChains(b *testing.B) {
	ctx := context.Background()
	for _, n := range []int{0, 1, 3} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			uc := make([]UnaryClientInterceptor, n)
			sc := make([]StreamClientInterceptor, n)
			us := make([]UnaryServerInterceptor, n)
			ss := make([]StreamServerInterceptor, n)
			for i := range n {
				uc[i] = func(c context.Context, m string, r, p any, next UnaryInvoker) error { return next(c, m, r, p) }
				sc[i] = func(c context.Context, d *stream.Desc, m string, next Streamer) (stream.ClientStream, error) {
					return next(c, d, m)
				}
				us[i] = func(c context.Context, r any, _ *UnaryServerInfo, next UnaryHandler) (any, error) { return next(c, r) }
				ss[i] = func(s any, st stream.ServerStream, _ *StreamServerInfo, next stream.Handler) error {
					return next(s, st)
				}
			}
			a, c, d, e := chainUnaryClientInterceptors(
				uc,
			), chainStreamClientInterceptors(
				sc,
			), chainUnaryServerInterceptors(
				us,
			), chainStreamServerInterceptors(
				ss,
			)
			inv := func(context.Context, string, any, any) error { return nil }
			str := func(context.Context, *stream.Desc, string) (stream.ClientStream, error) { return nil, nil }
			uh := func(context.Context, any) (any, error) { return nil, nil }
			sh := func(any, stream.ServerStream) error { return nil }
			b.Run("unary_client", func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					if err := a(ctx, "/svc/Call", nil, nil, inv); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("stream_client", func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					if _, err := c(ctx, nil, "/svc/Call", str); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("unary_server", func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					if _, err := d(ctx, nil, nil, uh); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("stream_server", func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					if err := e(nil, nil, nil, sh); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
