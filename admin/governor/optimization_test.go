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

package governor

import (
	"encoding/json"
	"testing"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/stretchr/testify/require"
)

type customJSONConfig struct{}

func (customJSONConfig) MarshalJSON() ([]byte, error) {
	return []byte(`{"token":"synthetic","visible":1}`), nil
}

func TestRedactSnapshotSerializationCompatibility(t *testing.T) {
	var nilMap map[string]any
	var nilSlice []any
	for _, value := range []any{map[string]any{"map": nilMap, "slice": nilSlice, "empty": []any{}, "count": int64(7)}, map[string]any{"custom": customJSONConfig{}, "typed": map[string]string{"password": "synthetic"}}} {
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		want, err := redactConfig(raw, nil)
		require.NoError(t, err)
		got, err := redactSnapshot(value, nil)
		require.NoError(t, err)
		expected, err := json.Marshal(want)
		require.NoError(t, err)
		actual, err := json.Marshal(got)
		require.NoError(t, err)
		require.JSONEq(t, string(expected), string(actual))
	}
	cycle := map[string]any{}
	cycle["self"] = cycle
	_, err := redactSnapshot(cycle, nil)
	require.ErrorContains(t, err, "cyclic")
	_, err = redactSnapshot(map[string]any{"token": make(chan int)}, nil)
	require.ErrorContains(t, err, "unsupported type")
}

func TestFailedConfigPatchDoesNotPersist(t *testing.T) {
	s := &Server{configPatchData: map[string]any{"stable": true}}
	require.ErrorContains(
		t,
		s.applyConfigPatch([][]string{{"failed"}}, []any{true}),
		"not configured",
	)
	require.Equal(t, map[string]any{"stable": true}, s.configPatchData)
	s.manager = config.NewManager()
	require.NoError(t, s.manager.Close())
	require.ErrorContains(t, s.applyConfigPatch([][]string{{"failed"}}, []any{true}), "closed")
	require.Equal(t, map[string]any{"stable": true}, s.configPatchData)
}
