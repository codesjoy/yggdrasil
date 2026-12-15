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

package runtime

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/codesjoy/yggdrasil/v3/config"

	yassembly "github.com/codesjoy/yggdrasil/v3/assembly"
	"github.com/codesjoy/yggdrasil/v3/internal/settings"
)

// ReloadRequiresRestart reports whether the spec diff or changed paths require a full restart.
func ReloadRequiresRestart(
	diff *yassembly.SpecDiff,
	changedPaths []string,
	businessInputPaths []string,
	businessInstalled bool,
) bool {
	if businessInstalled && IntersectsPaths(changedPaths, businessInputPaths) {
		return true
	}
	if diff == nil || !diff.HasChanges {
		return false
	}
	for _, domain := range diff.AffectedDomains {
		switch domain {
		case "mode", "modules", "defaults", "chains", "overrides":
			return true
		}
	}
	return false
}

// ChangedConfigPaths returns deduplicated config paths that differ between two assembly results.
func ChangedConfigPaths(prevPlan, nextPlan *yassembly.Result) []string {
	if prevPlan == nil || nextPlan == nil {
		return nil
	}
	oldValue, err := rootAsAny(prevPlan.EffectiveResolved.Root)
	if err != nil {
		return nil
	}
	newValue, err := rootAsAny(nextPlan.EffectiveResolved.Root)
	if err != nil {
		return nil
	}
	changes := map[string]struct{}{}
	collectChangedPaths(
		"yggdrasil",
		lookupRootSection(oldValue),
		lookupRootSection(newValue),
		changes,
	)
	return dedupStrings(slices.Sorted(maps.Keys(changes)))
}

// ChangedSnapshotPaths compares complete candidate inputs using their actual keys.
func ChangedSnapshotPaths(previous, next config.Snapshot) []string {
	changes := map[string]struct{}{}
	collectSnapshotPaths("", previous.Value(), next.Value(), changes, map[snapshotMapPair]bool{})
	return slices.Sorted(maps.Keys(changes))
}

type snapshotMapPair struct {
	previous, next uintptr
}

func collectSnapshotPaths(
	prefix string,
	previous, next any,
	changes map[string]struct{},
	ancestors map[snapshotMapPair]bool,
) {
	if reflect.DeepEqual(previous, next) {
		return
	}
	oldMap, oldOK := previous.(map[string]any)
	newMap, newOK := next.(map[string]any)
	if oldOK && newOK {
		pair := snapshotMapPair{
			previous: reflect.ValueOf(oldMap).Pointer(),
			next:     reflect.ValueOf(newMap).Pointer(),
		}
		if ancestors[pair] {
			return
		}
		ancestors[pair] = true
		defer delete(ancestors, pair)
		keys := make(map[string]struct{}, len(oldMap)+len(newMap))
		for k := range oldMap {
			keys[k] = struct{}{}
		}
		for k := range newMap {
			keys[k] = struct{}{}
		}
		for k := range keys {
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			oldValue, oldPresent := oldMap[k]
			newValue, newPresent := newMap[k]
			if oldPresent != newPresent {
				changes[path] = struct{}{}
				continue
			}
			collectSnapshotPaths(path, oldValue, newValue, changes, ancestors)
		}
		return
	}
	changes[prefix] = struct{}{}
}

// CapabilityBindingsEqual reports whether two capability binding maps are equal.
func CapabilityBindingsEqual(left, right map[string][]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, leftValues := range left {
		rightValues, ok := right[key]
		if !ok {
			return false
		}
		if len(leftValues) != len(rightValues) {
			return false
		}
		for index := range leftValues {
			if leftValues[index] != rightValues[index] {
				return false
			}
		}
	}
	return true
}

func rootAsAny(root settings.Root) (any, error) {
	data, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func lookupRootSection(value any) any {
	root, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	return root["Yggdrasil"]
}

func collectChangedPaths(prefix string, oldValue, newValue any, changes map[string]struct{}) {
	switch oldMap := oldValue.(type) {
	case map[string]any:
		newMap, _ := newValue.(map[string]any)
		seen := map[string]struct{}{}
		for key := range oldMap {
			seen[key] = struct{}{}
		}
		for key := range newMap {
			seen[key] = struct{}{}
		}
		if len(seen) == 0 {
			return
		}
		for _, key := range slices.Sorted(maps.Keys(seen)) {
			nextPrefix := prefix + "." + strings.ToLower(key)
			collectChangedPaths(nextPrefix, oldMap[key], newMap[key], changes)
		}
	default:
		if !valuesEqual(oldValue, newValue) {
			changes[prefix] = struct{}{}
		}
	}
}

func valuesEqual(left, right any) bool {
	leftBytes, leftErr := json.Marshal(left)
	rightBytes, rightErr := json.Marshal(right)
	if leftErr != nil || rightErr != nil {
		return reflect.DeepEqual(left, right)
	}
	return string(leftBytes) == string(rightBytes)
}

// IntersectsPaths reports whether any path in left matches or is a prefix of any path in right.
func IntersectsPaths(left, right []string) bool {
	for _, leftItem := range left {
		for _, rightItem := range right {
			if pathPrefixMatch(leftItem, rightItem) {
				return true
			}
		}
	}
	return false
}

func pathPrefixMatch(left, right string) bool {
	if left == right {
		return true
	}
	return strings.HasPrefix(left, right+".") || strings.HasPrefix(right, left+".")
}

func dedupStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// LoggingSnapshotLevelsOnlyChanged restricts the reload exemption to known level keys.
func LoggingSnapshotLevelsOnlyChanged(previous, next config.Snapshot) bool {
	strip := func(snapshot config.Snapshot) map[string]any {
		logging := snapshot.Section("yggdrasil", "observability", "logging").Map()
		delete(logging, "level")
		delete(logging, "remote_level")
		outputs, _ := logging["outputs"].([]any)
		for _, output := range outputs {
			if fields, ok := output.(map[string]any); ok {
				delete(fields, "level")
			}
		}
		handlers, _ := logging["handlers"].(map[string]any)
		handler, _ := handlers["default"].(map[string]any)
		payload, _ := handler["config"].(map[string]any)
		delete(payload, "level")
		if len(logging) == 0 {
			return nil
		}
		return logging
	}
	return reflect.DeepEqual(strip(previous), strip(next))
}
