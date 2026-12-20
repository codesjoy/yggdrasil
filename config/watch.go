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
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"github.com/codesjoy/yggdrasil/v3/config/source"
)

type watcher struct {
	id      uint64
	path    []string
	key     string
	fn      func(Snapshot)
	onError func(error)
}

type notification struct {
	fn       func(Snapshot)
	snapshot Snapshot
}

// Length prefixes distinguish literal dots and empty segments in paths.
func subscriptionKey(path []string) string {
	var key []byte
	for _, segment := range path {
		key = strconv.AppendInt(key, int64(len(segment)), 10)
		key = append(key, ':')
		key = append(key, segment...)
	}
	return string(key)
}

func (m *Manager) watch(path []string, fn func(Snapshot), onError ...func(error)) func() {
	if fn == nil {
		return func() {}
	}
	var errorFn func(error)
	if len(onError) > 0 {
		errorFn = onError[0]
	}

	m.mu.Lock()
	if m.closed.Load() {
		m.mu.Unlock()
		return func() {}
	}
	m.nextWatchID++
	id := m.nextWatchID
	storedPath := append([]string(nil), path...)
	m.watchers = append(m.watchers, watcher{
		id:      id,
		path:    storedPath,
		key:     subscriptionKey(storedPath),
		fn:      fn,
		onError: errorFn,
	})
	snapshot := m.Section(storedPath...)
	m.mu.Unlock()

	fn(snapshot)

	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.watchers = slices.DeleteFunc(m.watchers, func(item watcher) bool {
			return item.id == id
		})
	}
}

// Watch subscribes changes for a snapshot subsection.
// The callback is invoked once immediately with the current snapshot.
func (m *Manager) Watch(path []string, fn func(Snapshot)) func() {
	return m.watch(path, fn)
}

// WatchWithError subscribes to changes and reports source update and watch errors.
// The success callback is invoked once immediately with the current snapshot.
func (m *Manager) WatchWithError(
	path []string,
	fn func(Snapshot),
	onError func(error),
) func() {
	return m.watch(path, fn, onError)
}

func (m *Manager) startSourceWatch(item layer) {
	if item.changes != nil && !m.closed.Load() {
		go m.watchLayer(item.name, item.watchID, item.changes, item.stop)
	}
}

func (m *Manager) watchLayer(
	name string,
	id uint64,
	changes <-chan source.Data,
	stop <-chan struct{},
) {
	for {
		select {
		case <-stop:
			return
		case payload, ok := <-changes:
			if !ok {
				m.reportSourceState(name, id, SourceWatchStopped,
					fmt.Errorf("config layer %q: %w", name, ErrSourceWatchStopped))
				return
			}
			m.mu.Lock()
			if !m.activeLocked(name, id) {
				m.mu.Unlock()
				return
			}
			m.watchWG.Add(1)
			m.mu.Unlock()
			data, typed, err := source.DecodeMap(payload)
			var notify []notification
			if err == nil {
				notify, err = m.updateLayer(name, id, data, typed)
			} else {
				err = fmt.Errorf("config layer %q watch decode failed: %w", name, err)
			}
			// Never wait for the callback that called Close.
			m.watchWG.Done()
			if err != nil {
				m.reportSourceState(name, id, SourceWatchFailed, err)
			} else {
				m.reportSourceState(name, id, SourceWatchRecovered, nil)
				// Once committed, a snapshot notification belongs to the Manager,
				// even if an identical layer replaces its source before dispatch.
				m.dispatch(notify)
			}
		}
	}
}

func (m *Manager) activeLocked(name string, id uint64) bool {
	return !m.closed.Load() && id != 0 && m.layers[name].watchID == id
}

func (m *Manager) updateLayer(
	name string,
	id uint64,
	data map[string]any,
	typed bool,
) ([]notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.activeLocked(name, id) {
		return nil, nil
	}
	next := m.layers[name]
	unchanged := equalLayerData(next.data, data)
	if unchanged && m.sourceFailures[name].State != SourceWatchFailed {
		return nil, nil
	}
	next.data = data
	next.typed = typed
	if err := m.checkFile(next, "Reload"); err != nil {
		return nil, err
	}
	if unchanged {
		return nil, nil
	}
	m.layers[name] = next
	m.version++
	return m.publishSnapshotLocked(m.mergedSnapshot(), len(m.layers) == 1), nil
}

func (m *Manager) collectNotificationsLocked(prev, next Snapshot) []notification {
	if len(m.watchers) == 0 {
		return nil
	}
	type comparison struct {
		after   Snapshot
		changed bool
	}
	seen := make(map[string]comparison)
	var notify []notification
	for _, item := range m.watchers {
		result := comparison{after: next, changed: true}
		if len(item.path) > 0 {
			var ok bool
			if result, ok = seen[item.key]; !ok {
				before, had := lookupPath(prev.value, item.path)
				after, has := lookupPath(next.value, item.path)
				result = comparison{
					after:   Snapshot{value: after, typed: next.typed},
					changed: had != has || !reflect.DeepEqual(before, after),
				}
				if len(m.watchers) > 1 {
					seen[item.key] = result
				}
			}
		}
		if result.changed {
			if notify == nil {
				notify = make([]notification, 0, len(m.watchers))
			}
			notify = append(notify, notification{fn: item.fn, snapshot: result.after})
		}
	}
	return notify
}

func (m *Manager) dispatch(items []notification) {
	for _, item := range items {
		if m.closed.Load() {
			return
		}
		item.fn(item.snapshot)
	}
}

func (m *Manager) dispatchWatchError(name string, id uint64, err error) {
	m.mu.Lock()
	if !m.activeLocked(name, id) {
		m.mu.Unlock()
		return
	}
	var callbacks []func(error)
	for _, item := range m.watchers {
		if item.onError != nil {
			callbacks = append(callbacks, item.onError)
		}
	}
	m.mu.Unlock()
	for _, fn := range callbacks {
		if !m.sourceActive(name, id) {
			return
		}
		fn(err)
	}
}
