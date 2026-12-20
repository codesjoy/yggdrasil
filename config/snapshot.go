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

	"github.com/codesjoy/yggdrasil/v3/internal/configtree"
)

// Snapshot is an immutable configuration snapshot or subsection.
type Snapshot struct {
	value any
	typed bool // The tree may include typed references that mapstructure assigns directly.
}

// NewSnapshot creates a snapshot backed by a deep-cloned value.
func NewSnapshot(value any) Snapshot {
	v, typed := configtree.NormalizeSnapshot(value)
	return Snapshot{value: v, typed: typed}
}

// Section returns a nested immutable snapshot.
func (s Snapshot) Section(path ...string) Snapshot {
	if len(path) == 0 {
		return s
	}
	return Snapshot{value: lookupRaw(s.value, path...), typed: s.typed}
}

// Map returns the underlying value when it is a map.
func (s Snapshot) Map() map[string]any {
	if out, ok := s.value.(map[string]any); ok {
		return configtree.NormalizeMap(out)
	}
	return map[string]any{}
}

// Bytes returns the JSON representation of the snapshot.
func (s Snapshot) Bytes() []byte {
	data, _ := json.Marshal(s.value)
	return data
}

// Empty reports whether the snapshot contains no value.
func (s Snapshot) Empty() bool {
	return s.value == nil
}

// Value returns a normalized clone of the underlying value.
func (s Snapshot) Value() any {
	return configtree.NormalizeValue(s.value)
}

// Lookup returns a deep-cloned value from the given path.
func Lookup(value any, path ...string) any {
	return configtree.NormalizeValue(lookupRaw(value, path...))
}

func lookupRaw(value any, path ...string) any {
	v, _ := lookupPath(value, path)
	return v
}

func lookupPath(current any, path []string) (any, bool) {
	for _, segment := range path {
		values, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = values[segment]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

// SetPath writes a normalized value into the provided map using path segments.
func SetPath(dst map[string]any, value any, path ...string) {
	if len(path) == 0 {
		return
	}
	current := dst
	for _, segment := range path[:len(path)-1] {
		next, ok := current[segment].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[segment] = next
		}
		current = next
	}
	current[path[len(path)-1]] = configtree.NormalizeValue(value)
}
