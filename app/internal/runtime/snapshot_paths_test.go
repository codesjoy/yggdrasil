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

package runtime

import (
	"testing"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/stretchr/testify/require"
)

func TestChangedSnapshotPathsRetainsActualKeys(t *testing.T) {
	before := config.NewSnapshot(map[string]any{
		"yggdrasil": map[string]any{
			"clients": map[string]any{"MixedCaseService": map[string]any{"fast_fail": false}},
			"modules": map[string]any{"vendor": map[string]any{"value": 1}},
		},
		"business": map[string]any{"input_name": "old"},
	})
	after := config.NewSnapshot(map[string]any{
		"yggdrasil": map[string]any{
			"clients": map[string]any{"MixedCaseService": map[string]any{"fast_fail": true}},
			"modules": map[string]any{"vendor": map[string]any{"value": 2}},
		},
		"business": map[string]any{"input_name": "new"},
	})
	require.Equal(
		t,
		[]string{
			"business.input_name",
			"yggdrasil.clients.MixedCaseService.fast_fail",
			"yggdrasil.modules.vendor.value",
		},
		ChangedSnapshotPaths(before, after),
	)
}

func TestChangedSnapshotPathsHandlesCyclesAndNullKeys(t *testing.T) {
	before := map[string]any{"value": 1, "removed": nil}
	after := map[string]any{"value": 2, "added": nil}
	before["self"] = before
	after["self"] = after
	require.Equal(
		t,
		[]string{"added", "removed", "value"},
		ChangedSnapshotPaths(config.NewSnapshot(before), config.NewSnapshot(after)),
	)
}
