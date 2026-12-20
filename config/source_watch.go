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
	"errors"
	"slices"
	"time"
)

// ErrSourceWatchStopped indicates that an active source's watch stream ended unexpectedly.
var ErrSourceWatchStopped = errors.New("config source watch stopped unexpectedly")

// SourceWatchState describes a source's watch health transition, independently of its content.
type SourceWatchState string

// Source watch health transitions.
const (
	SourceWatchFailed    SourceWatchState = "failed"
	SourceWatchRecovered SourceWatchState = "recovered"
	SourceWatchStopped   SourceWatchState = "stopped"
)

// SourceWatchEvent describes the health of the current watch generation of a named layer.
// Err is nil only for recovery. Errors may contain source details and should not be
// serialized directly into public diagnostics.
type SourceWatchEvent struct {
	Layer string
	State SourceWatchState
	Time  time.Time
	Err   error
}

type sourceWatcher struct {
	id uint64
	fn func(SourceWatchEvent)
}

// WatchSourceEvents subscribes to future source health transitions without replaying history.
// Callbacks execute synchronously outside manager locks and may call Close or unsubscribe.
func (m *Manager) WatchSourceEvents(fn func(SourceWatchEvent)) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if fn == nil || m.closed.Load() {
		return func() {}
	}
	m.nextWatchID++
	id := m.nextWatchID
	m.sourceWatchers = append(m.sourceWatchers, sourceWatcher{id: id, fn: fn})
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.sourceWatchers = slices.DeleteFunc(m.sourceWatchers, func(w sourceWatcher) bool {
			return w.id == id
		})
	}
}

// SourceWatchFailures returns a detached map of unresolved failures, keyed by layer name.
// Healthy or intentionally retired sources are absent. Health never changes config versions.
func (m *Manager) SourceWatchFailures() map[string]SourceWatchEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	failures := make(map[string]SourceWatchEvent, len(m.sourceFailures))
	for name, failure := range m.sourceFailures {
		failures[name] = failure
	}
	return failures
}

func (m *Manager) reportSourceState(name string, id uint64, state SourceWatchState, err error) {
	m.mu.Lock()
	if !m.activeLocked(name, id) {
		m.mu.Unlock()
		return
	}
	previous, wasFailed := m.sourceFailures[name]
	if state == SourceWatchRecovered {
		if !wasFailed {
			m.mu.Unlock()
			return
		}
		delete(m.sourceFailures, name)
	}
	event := SourceWatchEvent{Layer: name, State: state, Time: time.Now(), Err: err}
	if state != SourceWatchRecovered {
		if m.sourceFailures == nil {
			m.sourceFailures = make(map[string]SourceWatchEvent)
		}
		m.sourceFailures[name] = event
	}
	var callbacks []sourceWatcher
	if state != SourceWatchFailed || !wasFailed || previous.State != SourceWatchFailed {
		callbacks = slices.Clone(m.sourceWatchers)
	}
	m.mu.Unlock()
	for _, callback := range callbacks {
		if !m.sourceActive(name, id) {
			return
		}
		callback.fn(event)
	}
	if err != nil {
		m.dispatchWatchError(name, id, err)
	}
}

func (m *Manager) sourceActive(name string, id uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeLocked(name, id)
}
