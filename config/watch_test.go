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
	"sync/atomic"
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
	recovered := make(chan SourceWatchEvent, 1)
	m.WatchSourceEvents(func(event SourceWatchEvent) {
		if event.State == SourceWatchRecovered {
			recovered <- event
		}
	})
	stable := m.snapshot.Load()
	changes <- source.NewMapData(map[string]any{"reserved": false})
	select {
	case err := <-failed:
		require.ErrorContains(t, err, "reserved")
	case <-time.After(2 * time.Second):
		t.Fatal("missing conflict diagnostic")
	}
	require.Equal(t, 1, m.Section("value").Value())
	require.Equal(t, SourceWatchFailed, m.SourceWatchFailures()["live"].State)
	changes <- source.NewMapData(map[string]any{"value": 1})
	select {
	case event := <-recovered:
		require.Equal(t, "live", event.Layer)
	case <-time.After(2 * time.Second):
		t.Fatal("missing conflict recovery for unchanged content")
	}
	require.Same(t, stable, m.snapshot.Load())
	changes <- source.NewMapData(map[string]any{})
	waitFor(t, func() bool { return m.Section("value").Value() == 0 })
}

func TestSourceWatchFailureAndSameValueRecovery(t *testing.T) {
	manager := NewManager()
	defer func() { require.NoError(t, manager.Close()) }()
	changes := make(chan source.Data, 2)
	sourceLayer := &watchableTestSource{
		testSource: fileLayer(map[string]any{"value": true}), watchCh: changes,
	}
	require.NoError(t, manager.LoadLayer("live", PriorityRemote, sourceLayer))
	transitions := make(chan SourceWatchEvent, 4)
	manager.WatchSourceEvents(func(event SourceWatchEvent) { transitions <- event })
	var snapshots atomic.Int32
	manager.Watch([]string{"value"}, func(Snapshot) { snapshots.Add(1) })
	stable := manager.snapshot.Load()

	changes <- source.NewBytesData([]byte("invalid"), json.Unmarshal)
	select {
	case event := <-transitions:
		require.Equal(t, SourceWatchFailed, event.State)
		require.Equal(t, "live", event.Layer)
		require.Error(t, event.Err)
	case <-time.After(2 * time.Second):
		t.Fatal("watch failure was not reported")
	}
	require.Contains(t, manager.SourceWatchFailures(), "live")
	changes <- source.NewBytesData([]byte("still invalid"), json.Unmarshal)
	select {
	case event := <-transitions:
		t.Fatalf("repeated failure emitted another transition: %#v", event)
	case <-time.After(30 * time.Millisecond):
	}

	changes <- source.NewMapData(map[string]any{"value": true})
	select {
	case event := <-transitions:
		require.Equal(t, SourceWatchRecovered, event.State)
		require.Nil(t, event.Err)
	case <-time.After(2 * time.Second):
		t.Fatal("same-value recovery was not reported")
	}
	require.Empty(t, manager.SourceWatchFailures())
	require.Same(t, stable, manager.snapshot.Load())
	require.EqualValues(t, 1, snapshots.Load())
}

func TestUnexpectedWatchCloseIsReported(t *testing.T) {
	manager := NewManager()
	changes := make(chan source.Data)
	sourceLayer := &watchableTestSource{
		testSource: fileLayer(map[string]any{"value": true}), watchCh: changes,
	}
	require.NoError(t, manager.LoadLayer("live", PriorityRemote, sourceLayer))
	events := make(chan SourceWatchEvent, 1)
	manager.WatchSourceEvents(func(event SourceWatchEvent) { events <- event })
	errorsSeen := make(chan error, 1)
	manager.WatchWithError(nil, func(Snapshot) {}, func(err error) { errorsSeen <- err })
	close(changes)
	select {
	case event := <-events:
		require.Equal(t, SourceWatchStopped, event.State)
		require.ErrorIs(t, event.Err, ErrSourceWatchStopped)
	case <-time.After(2 * time.Second):
		t.Fatal("unexpected stream close was not reported")
	}
	select {
	case err := <-errorsSeen:
		require.ErrorIs(t, err, ErrSourceWatchStopped)
	case <-time.After(2 * time.Second):
		t.Fatal("WatchWithError did not receive termination")
	}
	require.NoError(t, manager.Close())
}

func TestSourceWatchCallbackCanCloseManager(t *testing.T) {
	manager := NewManager()
	changes := make(chan source.Data)
	require.NoError(t, manager.LoadLayer("live", PriorityFile, &watchableTestSource{
		testSource: fileLayer(map[string]any{"value": true}), watchCh: changes,
	}))
	done := make(chan error, 1)
	manager.WatchSourceEvents(func(SourceWatchEvent) { done <- manager.Close() })
	close(changes)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("closing the manager from a health callback blocked")
	}
}

func TestSourceWatchRetirementClearsHealth(t *testing.T) {
	for _, action := range []string{"replace", "release", "close"} {
		t.Run(action, func(t *testing.T) {
			manager := NewManager()
			t.Cleanup(func() { require.NoError(t, manager.Close()) })
			changes := make(chan source.Data, 1)
			events := make(chan SourceWatchEvent, 2)
			manager.WatchSourceEvents(func(event SourceWatchEvent) { events <- event })
			var batch *Batch
			require.NoError(t, manager.LoadBatch(t.Context(), func(b *Batch) error {
				batch = b
				return b.LoadLayer("live", PriorityFile, &watchableTestSource{
					testSource: fileLayer(map[string]any{"value": true}), watchCh: changes,
				})
			}))
			changes <- source.NewBytesData([]byte("invalid"), json.Unmarshal)
			select {
			case event := <-events:
				require.Equal(t, SourceWatchFailed, event.State)
			case <-time.After(2 * time.Second):
				t.Fatal("missing source failure")
			}

			switch action {
			case "replace":
				require.NoError(t, manager.LoadLayer("live", PriorityFile,
					fileLayer(map[string]any{"value": true})))
			case "release":
				require.NoError(t, batch.ReleaseSources())
			case "close":
				require.NoError(t, manager.Close())
			}
			close(changes)
			require.Empty(t, manager.SourceWatchFailures())
			select {
			case event := <-events:
				t.Fatalf("retirement emitted a health event: %#v", event)
			case <-time.After(30 * time.Millisecond):
			}
		})
	}
}
