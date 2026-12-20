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

package config

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codesjoy/yggdrasil/v3/config/source"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
	"github.com/codesjoy/yggdrasil/v3/internal/configtree"
)

func TestMergeMatchesAscendingReference(t *testing.T) {
	// Exhaust all triples, including map -> scalar -> map (a merge is not associative).
	values := []any{
		nil,
		1,
		[]any{"a"},
		map[string]any{"a": 1},
		map[string]any{"b": 2},
		map[string]any{"a": map[string]any{"c": 3}},
	}
	for _, a := range values {
		for _, b := range values {
			for _, c := range values {
				m := NewManager()
				want := map[string]any{}
				for i, v := range []any{a, b, c} {
					name := strconv.Itoa(i)
					data := map[string]any{"root": v}
					want = configtree.MergeMaps(want, data)
					require.NoError(t, m.LoadLayer(name, Priority(i), memory.NewSource(name, data)))
				}
				require.Equal(t, want, m.Snapshot().Map(), "%v, %v, %v", a, b, c)
				require.NoError(t, m.Close())
			}
		}
	}
}

func fileLayer(data map[string]any) *testSource {
	return &testSource{kind: "file", data: source.NewMapData(data)}
}

func TestFileConflictsAndLayerFallback(t *testing.T) {
	m := NewManager()
	defer m.Close()
	first := map[string]any{"app": map[string]any{"port": 12345, "list": []any{1}, "empty": nil}}
	require.NoError(t, m.LoadLayer("first", PriorityFile, fileLayer(first)))
	require.NoError(
		t,
		m.LoadLayer(
			"middle",
			PriorityFile,
			memory.NewSource("memory", map[string]any{"app": true}),
		),
	)
	require.NoError(
		t,
		m.LoadLayer(
			"second",
			PriorityFile,
			fileLayer(map[string]any{"app": map[string]any{"timeout": 2}}),
		),
	)
	old := m.Snapshot()
	for _, tc := range []struct {
		path string
		v    any
	}{
		{"app.port", map[string]any{"port": 12345}},
		{"app", true},
		{"app.list", map[string]any{"list": []any{2}}},
		{"app.empty", map[string]any{"empty": nil}},
	} {
		err := m.LoadLayer("second", PriorityFile, fileLayer(map[string]any{"app": tc.v}))
		for _, text := range []string{tc.path, "first", "second", "priority", "allow_file_override"} {
			require.ErrorContains(t, err, text)
		}
		require.NotContains(t, err.Error(), "12345")
		require.Equal(t, old.Map(), m.Snapshot().Map())
	}
	require.NoError(t, m.LoadLayer("second", PriorityRemote, fileLayer(first)))
	require.NoError(t, m.LoadLayer("second", PriorityRemote, fileLayer(nil)))
	require.Equal(t, true, m.Section("app").Value())
}

func TestPriorityAndOriginalOrder(t *testing.T) {
	m := NewManager()
	defer m.Close()
	for i := int(PriorityOverride); i >= 0; i-- {
		name := strconv.Itoa(i)
		require.NoError(
			t,
			m.LoadLayer(name, Priority(i), memory.NewSource(name, map[string]any{"key": i})),
		)
	}
	for i := int(PriorityOverride); i >= 0; i-- {
		require.Equal(t, i, m.Section("key").Value())
		name := strconv.Itoa(i)
		require.NoError(t, m.LoadLayer(name, Priority(i), memory.NewSource(name, nil)))
	}
	for _, name := range []string{"a", "b", "a"} {
		require.NoError(
			t,
			m.LoadLayer(name, PriorityFile, memory.NewSource(name, map[string]any{"key": name})),
		)
	}
	require.Equal(t, "b", m.Section("key").Value())
}
