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
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/codesjoy/yggdrasil/v3/config/source"
)

// Priority defines layer precedence.
type Priority uint8

// Layer priority levels, from lowest to highest precedence.
const (
	PriorityDefaults Priority = iota
	PriorityFile
	PriorityRemote
	PriorityEnv
	PriorityFlag
	PriorityOverride
)

type layer struct {
	name     string
	priority Priority
	order    uint64
	data     map[string]any
	typed    bool
	file     bool
	src      source.Source
	changes  <-chan source.Data
	stop     chan struct{}
	watchID  uint64
}

var (
	errManagerClosed = errors.New("config manager is closed")
	defaultManager   atomic.Pointer[Manager]
)

// Manager owns layered configuration sources and a current immutable snapshot.
type Manager struct {
	mu sync.Mutex
	layerSet
	version        uint64
	closed         atomic.Bool
	watchers       []watcher
	nextWatchID    uint64
	watchWG        sync.WaitGroup
	snapshot       atomic.Pointer[Snapshot]
	sourceWatchers []sourceWatcher
	sourceFailures map[string]SourceWatchEvent
}

// ManagerOption configures an independent manager before its first load.
type ManagerOption func(*layerSet)

// WithFileOverride explicitly enables or disables ordered same-priority file overrides.
func WithFileOverride(allow bool) ManagerOption {
	return func(s *layerSet) {
		s.allowOverride = allow
		s.policyFixed = true
	}
}

// NewManager creates an empty configuration manager.
func NewManager() *Manager { return NewManagerWithOptions() }

// NewManagerWithOptions creates a manager with explicit startup options.
func NewManagerWithOptions(options ...ManagerOption) *Manager {
	m := &Manager{layerSet: layerSet{layers: make(map[string]layer)}}
	for _, opt := range options {
		if opt != nil {
			opt(&m.layerSet)
		}
	}
	m.snapshot.Store(&Snapshot{value: map[string]any{}})
	return m
}

// Snapshot returns the current immutable snapshot.
func (m *Manager) Snapshot() Snapshot {
	return *m.snapshot.Load()
}

// Section returns a nested current snapshot.
func (m *Manager) Section(path ...string) Snapshot {
	return m.Snapshot().Section(path...)
}

// Bytes returns the JSON representation of the current snapshot.
func (m *Manager) Bytes() []byte {
	return m.Snapshot().Bytes()
}

// LoadLayer reads a source into a named layer and watches it when supported.
// Ownership transfers on success. A rejected source remains the caller's responsibility.
func (m *Manager) LoadLayer(name string, priority Priority, src source.Source) error {
	if m.closed.Load() {
		return errManagerClosed
	}
	next, err := readLayer(name, priority, src)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.closed.Load() {
		m.mu.Unlock()
		return errManagerClosed
	}
	for other, item := range m.layers {
		if name != other && sameSource(src, item.src) {
			m.mu.Unlock()
			return errors.New("config source already belongs to another layer")
		}
	}
	if err = m.checkFile(next, "Init"); err != nil {
		m.mu.Unlock()
		return err
	}
	prev := m.layers[name]
	next = m.put(next)
	delete(m.sourceFailures, name)
	m.version++
	var notify []notification
	samePriority := prev.name != "" && prev.priority == priority
	if !samePriority || !equalLayerData(prev.data, next.data) {
		notify = m.publishSnapshotLocked(m.mergedSnapshot(), len(m.layers) == 1 && samePriority)
	}
	m.mu.Unlock()
	retireSource(prev.src, prev.stop, src)
	m.dispatch(notify)
	m.startSourceWatch(next)
	return nil
}

func nilSource(src source.Source) bool {
	return src == nil ||
		reflect.ValueOf(src).Kind() == reflect.Pointer && reflect.ValueOf(src).IsNil()
}

func sameSource(a, b source.Source) bool {
	// Third-party sources can be values containing slices or maps.
	return reflect.ValueOf(a).Kind() == reflect.Pointer && a == b
}

func readLayer(name string, priority Priority, src source.Source) (layer, error) {
	if name == "" {
		return layer{}, errors.New("config layer name is required")
	}
	if nilSource(src) {
		return layer{}, errors.New("config source is nil")
	}
	payload, err := src.Read()
	if err != nil {
		return layer{}, err
	}
	data, typed, err := source.DecodeMap(payload)
	if err != nil {
		return layer{}, err
	}
	changes, stop, err := prepareSourceWatch(src)
	if err != nil {
		return layer{}, err
	}
	return layer{
		name:     name,
		priority: priority,
		src:      src,
		file:     src.Kind() == "file",
		data:     data,
		typed:    typed,
		changes:  changes,
		stop:     stop,
	}, nil
}

func prepareSourceWatch(src source.Source) (<-chan source.Data, chan struct{}, error) {
	watchable, ok := src.(source.Watchable)
	if !ok {
		return nil, nil, nil
	}
	changeCh, err := watchable.Watch()
	if err != nil {
		return nil, nil, err
	}
	if changeCh == nil {
		return nil, nil, nil
	}
	return changeCh, make(chan struct{}), nil
}

func retireSource(previous source.Source, stop chan struct{}, current source.Source) {
	if stop != nil {
		close(stop)
	}
	if previous != nil && !sameSource(previous, current) {
		_ = previous.Close()
	}
}

func (m *Manager) publishSnapshotLocked(next Snapshot, knownChanged bool) []notification {
	previous := m.Snapshot()
	if !knownChanged && reflect.DeepEqual(previous.value, next.value) {
		return nil
	}
	m.snapshot.Store(&next)
	return m.collectNotificationsLocked(previous, next)
}

// Close stops sources and waits for internal updates, but not for admitted callbacks.
// A callback may call Close. The last snapshot remains readable.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed.Swap(true) {
		m.mu.Unlock()
		return nil
	}
	layers := m.layers
	order := m.order
	m.layers = nil
	m.order = nil
	m.watchers = nil
	m.sourceWatchers = nil
	m.sourceFailures = nil
	m.mu.Unlock()
	var err error
	for i := len(order) - 1; i >= 0; i-- {
		err = errors.Join(err, closeLayer(layers[order[i]]))
	}
	m.watchWG.Wait()
	return err
}

func closeLayer(item layer) error {
	if item.stop != nil {
		close(item.stop)
	}
	if item.src != nil {
		return item.src.Close()
	}
	return nil
}

// Default returns the process-global configuration manager used by yggdrasil bootstrapping.
func Default() *Manager {
	if current := defaultManager.Load(); current != nil {
		return current
	}
	candidate := NewManager()
	if defaultManager.CompareAndSwap(nil, candidate) {
		return candidate
	}
	return defaultManager.Load()
}

// SetDefault swaps the process-global configuration manager and returns the previous one.
func SetDefault(next *Manager) *Manager {
	if next == nil {
		next = NewManager()
	}
	Default()
	return defaultManager.Swap(next)
}
