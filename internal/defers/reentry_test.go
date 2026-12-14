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

package defers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDoneAllowsReentryAndConsumesCallbacks(t *testing.T) {
	d := NewDefer()
	var order []int
	d.Register(
		func(context.Context) error { order = append(order, 1); return nil },
		func(ctx context.Context) error {
			order = append(order, 2)
			d.Register(func(context.Context) error { order = append(order, 3); return nil })
			return d.Done(ctx)
		},
	)
	require.NoError(t, d.Done(context.Background()))
	require.Equal(t, []int{2, 3, 1}, order)
	require.NoError(t, d.Done(context.Background()))
	require.Equal(t, []int{2, 3, 1}, order)
}
