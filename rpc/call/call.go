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

// Package call carries transport observations for a single logical outbound RPC.
package call

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Source identifies where a call terminated, independently of its status code.
type Source string

const (
	// Local denotes an RPC stopped before the transport was invoked.
	Local Source = "local"
	// Upstream denotes an observed peer response.
	Upstream Source = "upstream"
	// Transport denotes a failed attempt without a peer status.
	Transport Source = "transport"
	// Canceled denotes caller or client cancellation.
	Canceled Source = "canceled"
	// Deadline denotes a caller deadline, not an upstream DEADLINE_EXCEEDED.
	Deadline Source = "deadline"
)

// Result describes one framework attempt. A local rejection has no attempt number.
type Result struct {
	Attempt uint64
	Source  Source
	Err     error
}

// Reporter is an optional alternative to PickResult.Report for aware pickers.
type Reporter interface{ ReportAttempt(Result) }

// Binding describes effective client configuration after default selection.
type Binding struct {
	Service, Resolver, Balancer string
	Unary                       []string
	Stream                      []string
}

// Contributor declares ownership of outbound logical RPC checks. Multiple modules
// may contribute, but only one may own a given check for a binding.
type Contributor interface {
	GovernanceChecks(Binding) ([]string, error)
}

// StatusProvider supplies an App-local, detached diagnostic view.
type StatusProvider interface{ GovernanceStatus() any }

type (
	key        struct{}
	attemptKey struct{}
)

type logical struct {
	next       uint64
	last       *Result
	mu         sync.Mutex
	decisionMu sync.Mutex
	decisions  map[any]any
}

// Begin starts a new logical call, even when nested in another RPC.
func Begin(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, new(logical))
}

// Decision retains the first non-nil policy decision for a comparable provider key.
// Outside a framework RPC it simply evaluates choose.
func Decision(ctx context.Context, owner any, choose func() any) any {
	if ctx == nil {
		return choose()
	}
	l, _ := ctx.Value(key{}).(*logical)
	if l == nil {
		return choose()
	}
	l.decisionMu.Lock()
	defer l.decisionMu.Unlock()
	if prev := l.decisions[owner]; prev != nil {
		return prev
	}
	value := choose()
	if value != nil {
		if l.decisions == nil {
			l.decisions = make(map[any]any)
		}
		l.decisions[owner] = value
	}
	return value
}

// Attempt correlates a transport invocation with its logical RPC.
type Attempt struct {
	parent *logical
	number uint64
	peer   atomic.Bool
}

// BeginAttempt marks the handoff of an accepted pick to the transport.
func BeginAttempt(ctx context.Context) (context.Context, *Attempt) {
	l, _ := ctx.Value(key{}).(*logical)
	a := &Attempt{parent: l}
	if l != nil {
		l.mu.Lock()
		l.next++
		a.number = l.next
		l.last = nil
		l.mu.Unlock()
	}
	return context.WithValue(ctx, attemptKey{}, a), a
}

// MarkUpstream records receipt of a peer status, including trailers-only responses.
func MarkUpstream(ctx context.Context) {
	if a, ok := ctx.Value(attemptKey{}).(*Attempt); ok {
		a.peer.Store(true)
	}
}

// Finish classifies an attempt, preserving the error returned by the transport.
func (a *Attempt) Finish(err, cause error) Result {
	r := Result{Attempt: a.number, Err: err, Source: Transport}
	switch {
	case err == nil || a.peer.Load():
		r.Source = Upstream
	case errors.Is(cause, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		r.Source = Deadline
	case errors.Is(cause, context.Canceled) || errors.Is(err, context.Canceled):
		r.Source = Canceled
	}
	if l := a.parent; l != nil {
		l.mu.Lock()
		if a.number == l.next && l.last == nil {
			l.last = &r
		}
		l.mu.Unlock()
	}
	return r
}

// Outcome returns the actual transport outcome. False indicates legacy invocation
// outside the framework. A subsequent picker failure supersedes a failed attempt.
func Outcome(ctx context.Context) (Result, bool) {
	l, _ := ctx.Value(key{}).(*logical)
	if l == nil {
		return Result{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.last; r != nil {
		return *r, true
	}
	return Result{Source: Local}, true
}

// Reject records a terminal pre-transport rejection, including on a repick.
func Reject(ctx context.Context, err error) {
	if l, ok := ctx.Value(key{}).(*logical); ok {
		r := Result{Source: Local, Err: err}
		if ctx.Err() == context.Canceled {
			r.Source = Canceled
		} else if ctx.Err() == context.DeadlineExceeded {
			r.Source = Deadline
		}
		l.mu.Lock()
		l.last = &r
		l.mu.Unlock()
	}
}

// Event records low-volume policy diagnostics on the caller's active span.
func Event(ctx context.Context, stage, reason, rule, version string) {
	if ctx == nil {
		return
	}
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	span.AddEvent(
		"governance."+stage,
		trace.WithAttributes(
			attribute.String("reason", reason),
			attribute.String("rule", rule),
			attribute.String("version", version),
		),
	)
}
