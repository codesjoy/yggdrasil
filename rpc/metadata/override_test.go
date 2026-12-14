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

	"github.com/stretchr/testify/require"
)

func TestOverrideOutContextIsolation(t *testing.T) {
	original := Pairs("business", "one", "traceparent", "old")
	ctx := WithOutContext(context.Background(), original)
	require.Same(t, ctx, OverrideOutContext(ctx, nil))
	overlay := Pairs("traceparent", "new")
	next := OverrideOutContext(ctx, overlay)
	original["business"][0] = "mutated"
	overlay["traceparent"][0] = "mutated"
	got, ok := FromOutContext(next)
	require.True(t, ok)
	require.Equal(t, Pairs("business", "one", "traceparent", "new"), got)
	got["business"][0] = "changed"
	again, _ := FromOutContext(next)
	require.Equal(t, "one", again.Get("business")[0])
	previous, _ := FromOutContext(ctx)
	require.Equal(t, []string{"old"}, previous.Get("traceparent"))
}
