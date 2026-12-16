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

package call

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLogicalCall(t *testing.T) {
	ctx := Begin(t.Context())
	_, ok := Outcome(t.Context())
	require.False(t, ok)
	choose := func() any { return "primary" }
	require.Nil(t, Decision(ctx, "route", func() any { return nil }))
	require.Equal(t, "primary", Decision(ctx, "route", choose))
	require.Equal(t, "primary", Decision(ctx, "route", func() any { return "backup" }))
	require.Equal(t, "backup", Decision(Begin(ctx), "route", func() any { return "backup" }))
	_, first := BeginAttempt(ctx)
	secondCtx, second := BeginAttempt(ctx)
	first.Finish(errors.New("late"), nil)
	r, ok := Outcome(ctx)
	require.True(t, ok)
	require.Equal(t, Local, r.Source)
	MarkUpstream(secondCtx)
	r = second.Finish(errors.New("upstream status"), context.Canceled)
	require.Equal(t, Upstream, r.Source)
	require.Equal(t, uint64(2), r.Attempt)
	got, _ := Outcome(ctx)
	require.Equal(t, r, got)
	Reject(ctx, errors.New("no matching route"))
	got, _ = Outcome(ctx)
	require.Equal(t, Local, got.Source)
	for _, tc := range []struct {
		err, cause error
		source     Source
	}{{nil, nil, Upstream}, {errors.New("connect"), nil, Transport}, {context.Canceled, nil, Canceled}, {errors.New("read"), context.DeadlineExceeded, Deadline}} {
		_, a := BeginAttempt(ctx)
		require.Equal(t, tc.source, a.Finish(tc.err, tc.cause).Source)
	}
}
