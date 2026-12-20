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
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/codesjoy/yggdrasil/v3/config/source"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
)

func TestWatchCanCloseManager(t *testing.T) {
	for _, test := range []string{"update", "error"} {
		t.Run(test, func(t *testing.T) {
			m := NewManager()
			changes := make(chan source.Data, 1)
			src := &watchableTestSource{testSource: fileLayer(map[string]any{}), watchCh: changes}
			require.NoError(t, m.LoadLayer("live", PriorityFile, src))
			done := make(chan error, 1)
			m.WatchWithError(nil, func(s Snapshot) {
				if !s.Section("key").Empty() {
					done <- m.Close()
				}
			}, func(error) { done <- m.Close() })
			late := make(chan struct{}, 1)
			m.WatchWithError(nil, func(s Snapshot) {
				if !s.Section("key").Empty() {
					late <- struct{}{}
				}
			}, func(error) { late <- struct{}{} })
			if test == "update" {
				changes <- source.NewMapData(map[string]any{"key": true})
			} else {
				changes <- source.NewBytesData([]byte("["), json.Unmarshal)
			}
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(2 * time.Second):
				t.Fatal("callback blocked in Close")
			}
			require.NoError(t, m.Close())
			require.Equal(t, int32(1), src.closeCount)
			require.Equal(t, test == "error", m.Section("key").Empty())
			require.Empty(t, late)
		})
	}
}

func TestWatchMissingAndNull(t *testing.T) {
	m := NewManager()
	defer m.Close()
	counts := [3]int{}
	for i := range 2 {
		m.Watch([]string{"a.b"}, func(s Snapshot) { require.True(t, s.Empty()); counts[i]++ })
	}
	m.Watch([]string{"a", "b"}, func(Snapshot) { counts[2]++ })
	var cancel func()
	calls := 0
	cancel = m.Watch(nil, func(Snapshot) {
		calls++
		if cancel != nil {
			cancel()
		}
	})
	for _, data := range []map[string]any{{"a.b": nil}, {"a.b": nil, "other": true}, {}} {
		require.NoError(t, m.LoadLayer("live", PriorityRemote, memory.NewSource("live", data)))
	}
	require.Equal(t, [3]int{3, 3, 1}, counts)
	require.Equal(t, 2, calls)
}

func TestWatchRejectsConflictsAndRecovers(t *testing.T) {
	m := NewManager()
	defer m.Close()
	changes := make(chan source.Data, 2)
	src := &watchableTestSource{testSource: fileLayer(map[string]any{"value": 1}), watchCh: changes}
	require.NoError(
		t,
		m.LoadLayer("base", PriorityDefaults, memory.NewSource("base", map[string]any{"value": 0})),
	)
	require.NoError(t, m.LoadLayer("live", PriorityFile, src))
	require.NoError(
		t,
		m.LoadLayer("fixed", PriorityFile, fileLayer(map[string]any{"reserved": true})),
	)
	failed := make(chan error, 1)
	m.WatchWithError(nil, func(Snapshot) {}, func(err error) { failed <- err })
	changes <- source.NewMapData(map[string]any{"reserved": false})
	select {
	case err := <-failed:
		require.ErrorContains(t, err, "reserved")
	case <-time.After(2 * time.Second):
		t.Fatal("missing conflict diagnostic")
	}
	require.Equal(t, 1, m.Section("value").Value())
	changes <- source.NewMapData(map[string]any{})
	waitFor(t, func() bool { return m.Section("value").Value() == 0 })
}
