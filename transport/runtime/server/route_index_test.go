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

package server

import (
	"context"
	"testing"

	"github.com/codesjoy/yggdrasil/v3/rpc/interceptor"
	"github.com/codesjoy/yggdrasil/v3/rpc/status"
	"github.com/codesjoy/yggdrasil/v3/rpc/stream"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/code"
)

func TestRegisteredRoutesKeepDispatchCompatibility(t *testing.T) {
	s := newTestServer()
	var calls int
	s.RegisterService(&ServiceDesc{
		ServiceName: "svc",
		HandlerType: (*TestService)(nil),
		Methods: []MethodDesc{
			{
				MethodName: "Unary",
				Handler: func(any, context.Context, func(any) error, interceptor.UnaryServerInterceptor) (any, error) {
					calls++
					return "reply", nil
				},
			},
		},
		Streams: []stream.Desc{
			{
				StreamName: "Stream",
				Handler:    func(any, stream.ServerStream) error { calls++; return nil },
			},
		},
	}, &TestServiceImpl{})
	for _, method := range []string{"/svc/Unary", "svc/Unary", "/svc/Stream", "svc/Stream"} {
		ss := &testServerStream{method: method}
		s.handleStream(ss)
		require.NoError(t, ss.finishErr)
	}
	require.Equal(t, 4, calls)
	for _, test := range []struct{ method, message string }{
		{"malformed", "malformed method name"}, {"/absent/Unary", "unknown service absent"}, {"/svc/Absent", "unknown method Absent for service svc"},
	} {
		ss := &testServerStream{method: test.method}
		s.handleStream(ss)
		require.Equal(t, code.Code_UNIMPLEMENTED, status.FromError(ss.finishErr).Code())
		require.ErrorContains(t, ss.finishErr, test.message)
	}
}
