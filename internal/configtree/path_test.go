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

// Package configtree provides internal configuration tree normalization helpers.
package configtree

import (
	"testing"

	"github.com/codesjoy/pkg/utils/xmap"
	"github.com/stretchr/testify/require"
)

func TestMergePathMatchesLayerConflictRules(t *testing.T) {
	cases := []struct {
		path  []string
		value any
	}{
		{[]string{"a"}, 1},
		{[]string{"a", "b"}, 2},
		{[]string{"a"}, "ignored"},
		{[]string{"a"}, 3},
		{[]string{"x", "y"}, []string{"one"}},
		{[]string{"x"}, false},
		{[]string{"x", "z"}, true},
		{[]string{"x"}, map[string]any{"y": []string{"two"}, "more": 1}},
	}
	got, want := map[string]any{}, map[string]any{}
	for _, item := range cases {
		tree := item.value
		for i := len(item.path) - 1; i >= 0; i-- {
			tree = map[string]any{item.path[i]: tree}
		}
		xmap.MergeStringMap(want, tree.(map[string]any))
		MergePath(got, item.path, item.value)
		require.Equal(t, want, got)
	}
}
