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
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/codesjoy/yggdrasil/v3/config/source"
)

// Batch stages sources for a single atomic publication. Use LoadLayer and
// Snapshot synchronously inside the LoadBatch callback only.
type Batch struct {
	layerSet
	current  Snapshot
	staged   []layer
	sources  map[source.Source]string
	failure  error
	conflict error
	manager  *Manager
	owned    []layerRef
}

type layerRef struct {
	name string
	id   uint64
}

// LoadBatch stages sources without holding the manager lock during I/O or fn.
// An error, cancellation, close or concurrent write discards the whole batch.
func (m *Manager) LoadBatch(ctx context.Context, fn func(*Batch) error) (err error) {
	if fn == nil {
		return errors.New("config batch callback is nil")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	if m.closed.Load() {
		m.mu.Unlock()
		return errManagerClosed
	}
	version := m.version
	b := &Batch{layerSet: m.layerSet, current: m.Snapshot()}
	b.layers = maps.Clone(m.layers)
	b.order = slices.Clone(m.order)
	m.mu.Unlock()
	// A candidate may shadow a live layer, but must never close its original
	// source on rollback. Keep source identities only for the batch's lifetime.
	b.sources = make(map[source.Source]string, len(b.layers))
	for name, item := range b.layers {
		if reflect.ValueOf(item.src).Kind() == reflect.Pointer {
			b.sources[item.src] = name
		}
	}
	defer func() {
		if b.manager == nil {
			for i := len(b.staged) - 1; i >= 0; i-- {
				err = errors.Join(err, closeLayer(b.staged[i]))
			}
		}
		// A caller may retain ReleaseSources. Do not keep historical trees alive.
		b.layerSet = layerSet{}
		b.staged = nil
		b.sources = nil
		b.current = Snapshot{}
	}()
	if err = fn(b); err != nil {
		return err
	}
	if b.failure != nil {
		return b.failure
	}
	if !b.allowOverride && b.conflict != nil {
		return b.conflict
	}
	return m.commitBatch(ctx, b, version)
}

// Snapshot returns the immutable candidate including all preceding loads.
func (b *Batch) Snapshot() Snapshot {
	if b.current.Empty() && b.layers != nil {
		b.current = b.mergedSnapshot()
	}
	return b.current
}

// SetFileOverride applies an explicit startup option before sources are staged.
// A manager's established policy cannot be changed by a later batch.
func (b *Batch) SetFileOverride(allow bool) error {
	if b.layers == nil || b.manager != nil || len(b.staged) != 0 ||
		b.policyFixed && allow != b.allowOverride {
		return errors.New("config file override policy is already fixed")
	}
	b.allowOverride = allow
	b.policyFixed = true
	return nil
}

// LoadMainFile stages the main file and resolves its startup-only override
// setting from that file alone, never from an environment or remote layer.
func (b *Batch) LoadMainFile(name string, src source.Source) error {
	return b.load(name, PriorityFile, src, true)
}

// LoadLayer takes ownership of a new source even on failure. Replacing a
// previously published layer never retires the old source before commit.
func (b *Batch) LoadLayer(name string, priority Priority, src source.Source) error {
	return b.load(name, priority, src, false)
}

func (b *Batch) load(name string, priority Priority, src source.Source, main bool) (err error) {
	if b.layers == nil || b.manager != nil {
		return errors.New("config batch is closed")
	}
	defer func() {
		if err != nil && b.failure == nil {
			b.failure = err
		}
	}()
	if nilSource(src) {
		return errors.New("config source is nil")
	}
	if reflect.ValueOf(src).Kind() == reflect.Pointer {
		if owner, ok := b.sources[src]; ok {
			return fmt.Errorf("config source already belongs to layer %q", owner)
		}
		b.sources[src] = name
	}
	// Record ownership before Read or Watch can fail.
	b.staged = append(b.staged, layer{src: src})
	if b.failure != nil {
		return b.failure
	}
	next, err := readLayer(name, priority, src)
	if err != nil {
		return err
	}
	index := len(b.staged) - 1
	b.staged[index] = next
	if err = b.validateLayer(next, main); err != nil {
		return err
	}
	b.staged[index] = b.put(next)
	b.current = Snapshot{}
	return nil
}

func (b *Batch) validateLayer(next layer, main bool) error {
	if main && !next.file {
		return errors.New("main config source must be a file")
	}
	if main && !b.policyFixed {
		raw, exists := lookupPath(next.data, []string{"yggdrasil", "config", "allow_file_override"})
		if exists {
			allow, ok := raw.(bool)
			if !ok {
				return errors.New("yggdrasil.config.allow_file_override must be a boolean")
			}
			b.allowOverride = allow
		}
		b.policyFixed = true
	}
	for _, item := range b.staged[:len(b.staged)-1] {
		if next.name == item.name && (next.file || item.file) {
			return fmt.Errorf(
				"stage=Init target=config:%s reason=duplicate file layer "+
					"priority=%d fix=use unique layer names",
				next.name,
				next.priority,
			)
		}
	}
	// Bootstrap files can precede the main file that opts in to overrides.
	if b.conflict == nil {
		b.conflict = b.checkFile(next, "Init")
	}
	if b.policyFixed && !b.allowOverride && b.conflict != nil {
		return b.conflict
	}
	return nil
}

func (m *Manager) commitBatch(ctx context.Context, b *Batch, version uint64) error {
	snapshot := b.Snapshot()
	m.mu.Lock()
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return err
	}
	if m.closed.Load() {
		m.mu.Unlock()
		return errManagerClosed
	}
	if version != m.version {
		m.mu.Unlock()
		return errors.New("config manager changed during batch load")
	}
	var retired []layer
	installed := make([]layer, 0, len(b.staged))
	b.owned = make([]layerRef, 0, len(b.staged))
	for _, item := range b.staged {
		if item.watchID != b.layers[item.name].watchID {
			retired = append(retired, item)
			continue
		}
		if old, ok := m.layers[item.name]; ok {
			retired = append(retired, old)
		}
		delete(m.sourceFailures, item.name)
		installed = append(installed, item)
		b.owned = append(b.owned, layerRef{name: item.name, id: item.watchID})
	}
	b.manager = m
	if len(installed) == 0 && b.policyFixed == m.policyFixed {
		m.mu.Unlock()
		return nil
	}
	b.policyFixed = true
	m.layerSet = b.layerSet
	m.version++
	notify := m.publishSnapshotLocked(snapshot, false)
	m.mu.Unlock()
	for i := len(retired) - 1; i >= 0; i-- {
		_ = closeLayer(retired[i])
	}
	m.dispatch(notify)
	for _, item := range installed {
		m.startSourceWatch(item)
	}
	return nil
}

// ReleaseSources detaches and closes only this batch's still-current sources
// after a successful LoadBatch. Shared managers keep their last values and all
// unrelated or subsequently replaced sources. Repeated calls are harmless.
func (b *Batch) ReleaseSources() error {
	m := b.manager
	if m == nil {
		return nil
	}
	m.mu.Lock()
	var retired []layer
	for _, ref := range b.owned {
		item := m.layers[ref.name]
		if item.watchID != ref.id {
			continue
		}
		retired = append(retired, item)
		delete(m.sourceFailures, ref.name)
		item.src = nil
		item.stop = nil
		item.changes = nil
		item.watchID = 0
		m.layers[ref.name] = item
	}
	if len(retired) > 0 {
		m.version++
	}
	m.mu.Unlock()
	var err error
	for i := len(retired) - 1; i >= 0; i-- {
		err = errors.Join(err, closeLayer(retired[i]))
	}
	return err
}
