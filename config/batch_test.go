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
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codesjoy/yggdrasil/v3/config/source"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
)

type orderedSource struct {
	*testSource
	order *[]string
}

func (s *orderedSource) Close() error {
	*s.order = append(*s.order, s.name)
	return s.testSource.Close()
}

func TestBatchRollbackKeepsPreviousWatcher(t *testing.T) {
	m := NewManager()
	defer m.Close()
	changes := make(chan source.Data, 1)
	old := &watchableTestSource{testSource: fileLayer(map[string]any{"old": 1}), watchCh: changes}
	require.NoError(t, m.LoadLayer("live", PriorityFile, old))
	var order []string
	readErr := errors.New("read failure")
	closeErr := errors.New("close failure")
	first := &orderedSource{testSource: fileLayer(map[string]any{"next": 2}), order: &order}
	first.name = "first"
	first.closeErr = closeErr
	second := &orderedSource{
		testSource: &testSource{name: "second", readErr: readErr},
		order:      &order,
	}
	err := m.LoadBatch(t.Context(), func(b *Batch) error {
		require.NoError(t, b.LoadLayer("live", PriorityFile, first))
		require.Equal(t, 2, b.Snapshot().Section("next").Value())
		require.Equal(t, 1, m.Section("old").Value())
		return b.LoadLayer("other", PriorityRemote, second)
	})
	require.ErrorIs(t, err, readErr)
	require.ErrorIs(t, err, closeErr)
	require.Equal(t, []string{"second", "first"}, order)
	require.Zero(t, old.closeCount)
	changes <- source.NewMapData(map[string]any{"old": 3})
	waitFor(t, func() bool { return m.Section("old").Value() == 3 })
}

func TestBatchPublishesOnceAndReleasesOnlyCurrentSources(t *testing.T) {
	m := NewManager()
	before := fileLayer(map[string]any{"before": true})
	require.NoError(t, m.LoadLayer("base", PriorityDefaults, before))
	var snapshots []Snapshot
	m.Watch(nil, func(s Snapshot) { snapshots = append(snapshots, s) })
	a := fileLayer(map[string]any{"a": 1})
	b := fileLayer(map[string]any{"b": 2})
	var batch *Batch
	err := m.LoadBatch(t.Context(), func(next *Batch) error {
		batch = next
		require.NoError(t, next.LoadLayer("a", PriorityFile, a))
		first := next.Snapshot()
		require.NoError(t, next.LoadLayer("b", PriorityFile, b))
		require.True(t, first.Section("b").Empty())
		require.Len(t, snapshots, 1)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, snapshots, 2)
	require.Equal(t, map[string]any{"before": true, "a": 1, "b": 2}, snapshots[1].Map())
	require.Error(t, batch.LoadLayer("late", PriorityFile, b))
	replacement := fileLayer(map[string]any{"a": 3})
	require.NoError(t, m.LoadLayer("a", PriorityFile, replacement))
	require.NoError(t, batch.ReleaseSources())
	require.NoError(t, batch.ReleaseSources())
	require.Zero(t, before.closeCount)
	require.Zero(t, replacement.closeCount)
	require.Equal(t, 2, m.Section("b").Value())
	require.NoError(t, m.Close())
	for _, src := range []*testSource{before, a, b, replacement} {
		require.Equal(t, int32(1), src.closeCount)
	}
}

func TestBatchCommitGuard(t *testing.T) {
	for _, action := range []string{"cancel", "write", "close", "ignored error"} {
		t.Run(action, func(t *testing.T) {
			m := NewManager()
			defer m.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			src := fileLayer(map[string]any{"staged": true})
			err := m.LoadBatch(ctx, func(b *Batch) error {
				require.NoError(t, b.LoadLayer("staged", PriorityFile, src))
				switch action {
				case "cancel":
					cancel()
				case "write":
					return m.LoadLayer(
						"other",
						PriorityOverride,
						memory.NewSource("other", map[string]any{"live": true}),
					)
				case "close":
					return m.Close()
				case "ignored error":
					_ = b.LoadLayer("nil", PriorityDefaults, nil)
				}
				return nil
			})
			require.Error(t, err)
			require.Equal(t, int32(1), src.closeCount)
			require.True(t, m.Section("staged").Empty())
			if action == "write" {
				require.True(t, m.Section("live").Value().(bool))
			}
		})
	}
}

func TestBatchPolicyComesOnlyFromMainFile(t *testing.T) {
	m := NewManager()
	defer m.Close()
	main := fileLayer(
		map[string]any{
			"yggdrasil": map[string]any{"config": map[string]any{"allow_file_override": true}},
		},
	)
	require.NoError(t, m.LoadBatch(t.Context(), func(b *Batch) error {
		for _, name := range []string{"a", "b"} {
			require.NoError(
				t,
				b.LoadLayer(name, PriorityFile, fileLayer(map[string]any{"key": name})),
			)
		}
		return b.LoadMainFile("main", main)
	}))
	require.NoError(t, m.LoadLayer("main", PriorityFile, fileLayer(nil)))
	require.NoError(t, m.LoadLayer("a", PriorityFile, fileLayer(map[string]any{"key": "updated"})))
	require.Equal(t, "b", m.Section("key").Value())
	require.Error(
		t,
		m.LoadBatch(t.Context(), func(b *Batch) error { return b.SetFileOverride(false) }),
	)
}
