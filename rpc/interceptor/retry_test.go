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
	"testing"

	"github.com/codesjoy/yggdrasil/v3/rpc/stream"
	"github.com/stretchr/testify/require"
)

func TestChainsAllowRepeatedDownstreamCalls(t *testing.T) {
	ctx := context.Background()
	t.Run("unary client", func(t *testing.T) {
		var order []int
		retry := func(c context.Context, m string, r, p any, next UnaryInvoker) error {
			for range 2 {
				if err := next(c, m, r, p); err != nil {
					return err
				}
			}
			return nil
		}
		inner := func(id int) UnaryClientInterceptor {
			return func(c context.Context, m string, r, p any, next UnaryInvoker) error {
				order = append(order, id)
				return next(c, m, r, p)
			}
		}
		chain := chainUnaryClientInterceptors([]UnaryClientInterceptor{retry, inner(1), inner(2)})
		require.NoError(
			t,
			chain(
				ctx,
				"/s/m",
				nil,
				nil,
				func(context.Context, string, any, any) error { order = append(order, 3); return nil },
			),
		)
		require.Equal(t, []int{1, 2, 3, 1, 2, 3}, order)
	})
	t.Run("unary server", func(t *testing.T) {
		var order []int
		retry := func(c context.Context, r any, _ *UnaryServerInfo, next UnaryHandler) (any, error) {
			var out any
			var err error
			for range 2 {
				out, err = next(c, r)
				if err != nil {
					return nil, err
				}
			}
			return out, nil
		}
		inner := func(id int) UnaryServerInterceptor {
			return func(c context.Context, r any, _ *UnaryServerInfo, next UnaryHandler) (any, error) {
				order = append(order, id)
				return next(c, r)
			}
		}
		chain := chainUnaryServerInterceptors([]UnaryServerInterceptor{retry, inner(1), inner(2)})
		_, err := chain(
			ctx,
			nil,
			nil,
			func(context.Context, any) (any, error) { order = append(order, 3); return nil, nil },
		)
		require.NoError(t, err)
		require.Equal(t, []int{1, 2, 3, 1, 2, 3}, order)
	})
	t.Run("stream client", func(t *testing.T) {
		var order []int
		retry := func(c context.Context, d *stream.Desc, m string, next Streamer) (stream.ClientStream, error) {
			for range 2 {
				if _, err := next(c, d, m); err != nil {
					return nil, err
				}
			}
			return nil, nil
		}
		inner := func(id int) StreamClientInterceptor {
			return func(c context.Context, d *stream.Desc, m string, next Streamer) (stream.ClientStream, error) {
				order = append(order, id)
				return next(c, d, m)
			}
		}
		chain := chainStreamClientInterceptors([]StreamClientInterceptor{retry, inner(1), inner(2)})
		_, err := chain(
			ctx,
			nil,
			"/s/m",
			func(context.Context, *stream.Desc, string) (stream.ClientStream, error) {
				order = append(order, 3)
				return nil, nil
			},
		)
		require.NoError(t, err)
		require.Equal(t, []int{1, 2, 3, 1, 2, 3}, order)
	})
	t.Run("stream server", func(t *testing.T) {
		var order []int
		retry := func(s any, st stream.ServerStream, _ *StreamServerInfo, next stream.Handler) error {
			for range 2 {
				if err := next(s, st); err != nil {
					return err
				}
			}
			return nil
		}
		inner := func(id int) StreamServerInterceptor {
			return func(s any, st stream.ServerStream, _ *StreamServerInfo, next stream.Handler) error {
				order = append(order, id)
				return next(s, st)
			}
		}
		chain := chainStreamServerInterceptors([]StreamServerInterceptor{retry, inner(1), inner(2)})
		require.NoError(
			t,
			chain(
				nil,
				nil,
				nil,
				func(any, stream.ServerStream) error { order = append(order, 3); return nil },
			),
		)
		require.Equal(t, []int{1, 2, 3, 1, 2, 3}, order)
	})
}
