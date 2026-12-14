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

// Package configtree provides internal configuration tree normalization helpers.
package configtree

import "github.com/codesjoy/pkg/utils/xmap"

// MergePath adds a source value without replacing a differently typed destination.
// Intermediate scalar conflicts ignore the entire incoming subtree.
func MergePath(dst map[string]any, path []string, value any) {
	if len(path) == 0 {
		return
	}
	for _, part := range path[:len(path)-1] {
		existing, exists := dst[part]
		if !exists {
			next := make(map[string]any)
			dst[part] = next
			dst = next
			continue
		}
		next, ok := existing.(map[string]any)
		if !ok {
			return
		}
		dst = next
	}
	xmap.MergeStringMap(dst, map[string]any{path[len(path)-1]: value})
}
