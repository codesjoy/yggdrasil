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
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// layerSet owns the ordered layer descriptors, never the mutable contents of a tree.
// Candidates copy just the descriptors and order; existing trees are immutable.
type layerSet struct {
	layers        map[string]layer
	order         []string
	generation    uint64
	allowOverride bool
	policyFixed   bool
}

func (s *layerSet) put(next layer) layer {
	old, exists := s.layers[next.name]
	if exists {
		next.order = old.order
	} else {
		s.order = append(s.order, next.name)
		next.order = uint64(len(s.order))
	}
	s.generation++
	next.watchID = s.generation
	s.layers[next.name] = next
	if !exists || old.priority != next.priority {
		slices.SortFunc(s.order, func(a, b string) int {
			left, right := s.layers[a], s.layers[b]
			if left.priority != right.priority {
				return cmp.Compare(left.priority, right.priority)
			}
			return cmp.Compare(left.order, right.order)
		})
	}
	return next
}

func (s *layerSet) mergedSnapshot() Snapshot {
	var merged map[string]any
	var typed bool
	for _, name := range s.order {
		item := s.layers[name]
		typed = typed || item.typed
		merged, _ = mergeImmutableMaps(merged, item.data)
	}
	if merged == nil {
		merged = map[string]any{}
	}
	return Snapshot{value: merged, typed: typed}
}

// Compare common scalar fields directly instead of reflecting through the entire
// map. Both layer inputs are normalized, non-nil maps.
func equalLayerData(a, b map[string]any) bool {
	return maps.EqualFunc(a, b, func(left, right any) bool {
		switch left.(type) {
		case nil, string, bool, int, int64, uint64, float64:
			return left == right
		default:
			return reflect.DeepEqual(left, right)
		}
	})
}

// Apply overlays in ascending order: replacing a map with a scalar must discard
// all earlier fields. Start from the higher layer so fully shadowed trees need
// no copy. The bool reports whether the result differs from that layer.
func mergeImmutableMaps(low, high map[string]any) (map[string]any, bool) {
	if len(low) == 0 {
		return high, false
	}
	if len(high) == 0 {
		return low, true
	}
	var out map[string]any
	for key, value := range low {
		if overlay, exists := high[key]; exists {
			left, ok := value.(map[string]any)
			if !ok {
				continue
			}
			right, ok := overlay.(map[string]any)
			if !ok {
				continue
			}
			child, changed := mergeImmutableMaps(left, right)
			if !changed {
				continue
			}
			value = child
		}
		if out == nil {
			out = maps.Clone(high)
		}
		out[key] = value
	}
	if out == nil {
		return high, false
	}
	return out, true
}

// Check only pairs involving the incoming file. Comparing the original inputs
// keeps conflicts visible even when an intervening non-file layer masks a path.
func (s *layerSet) checkFile(next layer, stage string) error {
	if !next.file || s.allowOverride {
		return nil
	}
	for _, name := range s.order {
		other := s.layers[name]
		if name == next.name || !other.file || next.priority != other.priority {
			continue
		}
		if path := conflictingPath(other.data, next.data); path != nil {
			return fmt.Errorf(
				"stage=%s target=config:%s reason=duplicate file field layers=%q,%q "+
					"priority=%d fix=remove the duplicate or set "+
					"yggdrasil.config.allow_file_override=true",
				stage,
				strings.Join(path, "."),
				name,
				next.name,
				next.priority,
			)
		}
	}
	return nil
}

func conflictingPath(a, b map[string]any) []string {
	if len(a) > len(b) {
		a, b = b, a
	}
	var first []string
	for k, v := range a {
		w, ok := b[k]
		if !ok || first != nil && k >= first[0] {
			continue
		}
		left, lok := v.(map[string]any)
		right, rok := w.(map[string]any)
		if lok && rok {
			if nested := conflictingPath(left, right); nested != nil {
				first = append([]string{k}, nested...)
			}
		} else {
			first = []string{k}
		}
	}
	return first
}
