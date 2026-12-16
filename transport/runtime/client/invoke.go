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
	"sync"
	"time"

	"github.com/codesjoy/yggdrasil/v3/rpc/call"

	"github.com/codesjoy/yggdrasil/v3/rpc/metadata"
	"github.com/codesjoy/yggdrasil/v3/rpc/stream"
	"github.com/codesjoy/yggdrasil/v3/transport/runtime/client/balancer"
)

// Invoke performs a unary RPC and returns after the response is received into reply.
func (c *client) Invoke(ctx context.Context, method string, args, reply interface{}) error {
	ctx = call.Begin(metadata.WithStreamContext(ctx))
	if c.unaryInterceptor != nil {
		return c.unaryInterceptor(ctx, method, args, reply, c.invoke)
	}
	return c.invoke(ctx, method, args, reply)
}

// NewStream creates a new stream.
func (c *client) NewStream(
	ctx context.Context,
	desc *stream.Desc,
	method string,
) (stream.ClientStream, error) {
	ctx = call.Begin(ctx)
	if c.streamInterceptor != nil {
		return c.streamInterceptor(ctx, desc, method, c.newStream)
	}
	return c.newStream(ctx, desc, method)
}

func (c *client) newStream(
	ctx context.Context,
	desc *stream.Desc,
	method string,
) (stream.ClientStream, error) {
	st, err := c.openStream(ctx, desc, method)
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (c *client) openStream(
	ctx context.Context,
	desc *stream.Desc,
	method string,
) (*clientStream, error) {
	if err := c.waitForResolved(ctx); err != nil {
		call.Reject(ctx, err)
		return nil, err
	}
	pickInfo := balancer.RPCInfo{
		Ctx:    ctx,
		Method: method,
	}
	retries := 0
	for {
		r, err := c.pick(c.fastFail, pickInfo)
		if err != nil {
			call.Reject(ctx, err)
			return nil, err
		}

		attemptCtx, attempt := call.BeginAttempt(ctx)
		st, err := openPickedStream(attemptCtx, r, desc, method)
		if err == nil {
			cs := &clientStream{
				desc:         desc,
				ClientStream: st,
				pickResult:   r, attempt: attempt, cause: ctx.Err,
			}
			cs.watch(ctx, c.ctx)
			return cs, nil
		}
		reportAttempt(r, attempt.Finish(err, ctx.Err()))
		t := time.NewTimer(c.streamBackoff.Backoff(retries))
		select {
		case <-c.ctx.Done():
			t.Stop()
			call.Reject(ctx, ErrClientClosing)
			return nil, ErrClientClosing
		case <-ctx.Done():
			t.Stop()
			call.Reject(ctx, ctx.Err())
			return nil, ctx.Err()
		case <-t.C:
			retries++
		}
	}
}

func (c *client) invoke(ctx context.Context, method string, args, reply interface{}) error {
	cs, err := c.openStream(
		ctx,
		&stream.Desc{ServerStreams: false, ClientStreams: false},
		method,
	)
	if err != nil {
		return err
	}
	// A panic or early EOF bypasses the normal stream report path.
	defer func() {
		if cs.reported.CompareAndSwap(false, true) {
			cs.stopWatching()
			cancelPick(cs.pickResult)
		}
	}()
	if err = cs.SendMsg(args); err != nil {
		return err
	}
	err = cs.RecvMsg(reply)
	return err
}

func cancelPick(p balancer.PickResult) {
	if c, ok := p.(interface{ Cancel() }); ok {
		c.Cancel()
	}
}

func openPickedStream(
	ctx context.Context,
	p balancer.PickResult,
	desc *stream.Desc,
	method string,
) (stream.ClientStream, error) {
	returned := false
	defer func() {
		if !returned {
			cancelPick(p)
		}
	}()
	st, err := p.RemoteClient().NewStream(ctx, desc, method)
	returned = true
	return st, err
}

func reportAttempt(p balancer.PickResult, r call.Result) {
	if reporter, ok := p.(call.Reporter); ok {
		reporter.ReportAttempt(r)
		return
	}
	p.Report(r.Err)
}

// Do not call stream.Context here: grpc-go treats that as a retry commitment.
func (c *clientStream) watch(ctx, clientCtx context.Context) {
	var ready sync.WaitGroup
	ready.Add(1)
	cancel := func() {
		ready.Wait()
		err := ctx.Err()
		if err == nil {
			err = context.Canceled
		}
		c.reportResult(err)
	}
	stopCall := context.AfterFunc(ctx, cancel)
	stopClient := context.AfterFunc(clientCtx, cancel)
	c.stopWatching = func() { stopCall(); stopClient() }
	ready.Done()
}
