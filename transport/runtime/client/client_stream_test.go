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

package client

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codesjoy/yggdrasil/v3/rpc/call"

	"github.com/codesjoy/yggdrasil/v3/transport/runtime/client/balancer"

	"github.com/codesjoy/pkg/utils/xsync"
	"github.com/stretchr/testify/require"

	"github.com/codesjoy/yggdrasil/v3/rpc/metadata"
	"github.com/codesjoy/yggdrasil/v3/rpc/stream"
	remote "github.com/codesjoy/yggdrasil/v3/transport"
)

func TestClientStreamReportAndRecvPaths(t *testing.T) {
	t.Run("unary stream copies metadata and reports only once", func(t *testing.T) {
		ctx := metadata.WithStreamContext(context.Background())
		st := newMockClientStream(ctx)
		st.header = metadata.Pairs("h-key", "h-val")
		st.trailer = metadata.Pairs("t-key", "t-val")

		var reportCalls int32
		var reportedErr error
		cs := &clientStream{
			desc:         &stream.Desc{ServerStreams: false},
			ClientStream: st,
			pickResult: &mockPickResult{reportFunc: func(err error) {
				atomic.AddInt32(&reportCalls, 1)
				reportedErr = err
			}},
		}

		require.NoError(t, cs.RecvMsg(new(any)))
		require.NoError(t, cs.RecvMsg(new(any)))

		st.SetSendErr(errors.New("send failed"))
		require.Error(t, cs.SendMsg("x"))

		require.Equal(t, int32(1), atomic.LoadInt32(&reportCalls))
		require.NoError(t, reportedErr)

		header, ok := metadata.FromHeaderCtx(ctx)
		require.True(t, ok)
		require.Equal(t, "h-val", header.Get("h-key")[0])
		trailer, ok := metadata.FromTrailerCtx(ctx)
		require.True(t, ok)
		require.Equal(t, "t-val", trailer.Get("t-key")[0])
	})

	t.Run("server stream EOF reports success", func(t *testing.T) {
		st := newMockClientStream(context.Background())
		st.SetRecvErr(io.EOF)

		var calls int32
		var gotErr error
		cs := &clientStream{
			desc:         &stream.Desc{ServerStreams: true},
			ClientStream: st,
			pickResult: &mockPickResult{reportFunc: func(err error) {
				atomic.AddInt32(&calls, 1)
				gotErr = err
			}},
		}

		err := cs.RecvMsg(new(any))
		require.ErrorIs(t, err, io.EOF)
		require.Equal(t, int32(1), atomic.LoadInt32(&calls))
		require.NoError(t, gotErr)
	})

	t.Run("non EOF recv reports error", func(t *testing.T) {
		want := errors.New("recv failed")
		st := newMockClientStream(context.Background())
		st.SetRecvErr(want)

		var calls int32
		var gotErr error
		cs := &clientStream{
			desc:         &stream.Desc{ServerStreams: true},
			ClientStream: st,
			pickResult: &mockPickResult{reportFunc: func(err error) {
				atomic.AddInt32(&calls, 1)
				gotErr = err
			}},
		}

		err := cs.RecvMsg(new(any))
		require.ErrorIs(t, err, want)
		require.Equal(t, int32(1), atomic.LoadInt32(&calls))
		require.ErrorIs(t, gotErr, want)
	})
}

func TestClientInvokeCapturesResponseMetadata(t *testing.T) {
	ctx := metadata.WithStreamContext(metadata.WithOutContext(
		context.Background(),
		metadata.Pairs("x-request", "value"),
	))
	remoteClient := newMockRemoteClient("metadata", remote.Ready)
	remoteClient.newStreamFunc = func(
		ctx context.Context,
		_ *stream.Desc,
		_ string,
	) (stream.ClientStream, error) {
		st := newMockClientStream(ctx)
		st.header = metadata.Pairs("x-header", "value")
		st.trailer = metadata.Pairs("x-trailer", "done")
		return st, nil
	}
	picker := newMockPicker()
	picker.AddResult(newMockPickResult(remoteClient), nil)

	cli := &client{
		ctx:           context.Background(),
		fastFail:      true,
		resolvedEvent: xsync.NewEvent(),
		pickerSnap:    atomic.Pointer[pickerSnap]{},
	}
	cli.resolvedEvent.Fire()
	cli.pickerSnap.Store(&pickerSnap{picker: nil, blockingCh: make(chan struct{})})
	cli.updatePicker(picker)

	require.NoError(t, cli.Invoke(
		ctx,
		"/test.Service/Method",
		"request",
		new(string),
	))
	header, ok := metadata.FromHeaderCtx(ctx)
	require.True(t, ok)
	require.Equal(t, []string{"value"}, header.Get("x-header"))
	trailer, ok := metadata.FromTrailerCtx(ctx)
	require.True(t, ok)
	require.Equal(t, []string{"done"}, trailer.Get("x-trailer"))
}

type cancellablePick struct {
	*mockPickResult
	cancels int
}

func (p *cancellablePick) Cancel() { p.cancels++ }

type trackingPicker struct {
	pick *cancellablePick
}

func (p *trackingPicker) Next(balancer.RPCInfo) (balancer.PickResult, error) {
	return p.pick, nil
}

func TestUnaryAbortsReleasePick(t *testing.T) {
	remoteClient := newMockRemoteClient("a", remote.Ready)
	result := &cancellablePick{mockPickResult: newMockPickResult(remoteClient)}
	picker := &trackingPicker{pick: result}
	cli := &client{ctx: t.Context(), resolvedEvent: xsync.NewEvent()}
	cli.resolvedEvent.Fire()
	cli.pickerSnap.Store(&pickerSnap{picker: picker, blockingCh: make(chan struct{})})
	remoteClient.newStreamFunc = func(context.Context, *stream.Desc, string) (stream.ClientStream, error) { panic("interrupted") }
	require.Panics(t, func() { _ = cli.Invoke(t.Context(), "method", nil, nil) })
	require.Equal(t, 1, result.cancels)
	remoteClient.newStreamFunc = func(ctx context.Context, _ *stream.Desc, _ string) (stream.ClientStream, error) {
		st := newMockClientStream(ctx)
		st.SetSendErr(io.EOF)
		return st, nil
	}
	require.ErrorIs(t, cli.Invoke(t.Context(), "method", nil, nil), io.EOF)
	require.Equal(t, 2, result.cancels)
	remoteClient.SetState(remote.Idle)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := cli.pick(true, balancer.RPCInfo{Ctx: ctx})
	require.Error(t, err)
	require.Equal(t, 3, result.cancels)
}

func TestNewStreamErrorReturnsNilInterface(t *testing.T) {
	cli := &client{ctx: t.Context(), resolvedEvent: xsync.NewEvent()}
	cli.resolvedEvent.Fire()
	st, err := cli.NewStream(t.Context(), &stream.Desc{}, "method")
	require.ErrorIs(t, err, ErrClientClosing)
	require.True(t, st == nil)
}

type observedPick struct {
	*mockPickResult
	results chan call.Result
}

func (p *observedPick) ReportAttempt(r call.Result) { p.results <- r }
func TestStreamCancellationWithoutReads(t *testing.T) {
	for _, byClient := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		clientCtx, closeClient := context.WithCancel(t.Context())
		pick := &observedPick{
			newMockPickResult(newMockRemoteClient("a", remote.Ready)),
			make(chan call.Result, 2),
		}
		picker := newMockPicker()
		picker.AddResult(pick, nil)
		cli := &client{ctx: clientCtx, resolvedEvent: xsync.NewEvent()}
		cli.resolvedEvent.Fire()
		cli.pickerSnap.Store(&pickerSnap{picker: picker, blockingCh: make(chan struct{})})
		st, err := cli.NewStream(
			ctx,
			&stream.Desc{ServerStreams: true, ClientStreams: true},
			"method",
		)
		require.NoError(t, err)
		require.NoError(t, st.CloseSend())
		require.Empty(t, pick.results)
		if byClient {
			closeClient()
		} else {
			cancel()
		}
		select {
		case r := <-pick.results:
			require.Equal(t, call.Canceled, r.Source)
			require.Equal(t, uint64(1), r.Attempt)
		case <-time.After(time.Second):
			t.Fatal("pick was not released")
		}
		cancel()
		closeClient()
		st.(*clientStream).reportResult(nil)
		require.Empty(t, pick.results)
	}
}
