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

import "strings"

// Section is a typed view over a manager subsection.
type Section[T any] struct {
	manager *Manager
	path    []string
}

// Bind creates a typed section bound to the given manager path.
func Bind[T any](manager *Manager, path ...string) Section[T] {
	if manager == nil {
		manager = Default()
	}
	return Section[T]{
		manager: manager,
		path:    append([]string(nil), path...),
	}
}

// Current returns the current typed value for the section.
func (s Section[T]) Current() (T, error) {
	var out T
	err := s.manager.Section(s.path...).Decode(&out)
	return out, err
}

// Watch subscribes to typed section updates. The callback is invoked immediately.
func (s Section[T]) Watch(fn func(T, error)) func() {
	return s.manager.watch(s.path, func(snapshot Snapshot) {
		var out T
		err := snapshot.Decode(&out)
		if fn != nil {
			fn(out, err)
		}
	})
}

// View is an immutable, decode-capable config subsection.
type View interface {
	Path() string
	Decode(target any) error
	Sub(path string) View
	Exists() bool
}

type snapshotView struct {
	path     string
	snapshot Snapshot
}

// NewView creates a view from a snapshot and logical path.
func NewView(path string, snapshot Snapshot) View {
	return snapshotView{
		path:     strings.TrimSpace(path),
		snapshot: snapshot,
	}
}

func (v snapshotView) Path() string {
	return v.path
}

func (v snapshotView) Decode(target any) error {
	return v.snapshot.Decode(target)
}

func (v snapshotView) Sub(path string) View {
	path = strings.TrimSpace(path)
	if path == "" {
		return v
	}
	parts := splitDotPath(path)
	childPath := path
	if v.path != "" {
		childPath = v.path + "." + path
	}
	return snapshotView{
		path:     childPath,
		snapshot: v.snapshot.Section(parts...),
	}
}

func (v snapshotView) Exists() bool {
	return !v.snapshot.Empty()
}

func splitDotPath(path string) []string {
	raw := strings.Split(path, ".")
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		out = append(out, item)
	}
	return out
}
