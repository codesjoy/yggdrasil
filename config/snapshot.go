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
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/creasty/defaults"
	"github.com/mitchellh/mapstructure"

	"github.com/codesjoy/yggdrasil/v3/internal/configtree"
)

var defaultableTypes sync.Map // map[reflect.Type]bool

var decodeCloneTargets sync.Map // map[reflect.Type]bool

var decodeHookTargets sync.Map // map[reflect.Type]bool

var decodeSourceCloneCache sync.Map // map[decodeSourceKey]decodeSourceCacheEntry

var decodeSourceCloneCacheSize atomic.Int64

var setterType = reflect.TypeOf((*defaults.Setter)(nil)).Elem()

var textUnmarshalerType = reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()

var durationType = reflect.TypeOf(time.Duration(0))

var snapshotDecodeHook = mapstructure.ComposeDecodeHookFunc(
	mapstructure.TextUnmarshallerHookFunc(),
	mapstructure.StringToTimeDurationHookFunc(),
)

type decodeSourceKey struct {
	typ  reflect.Type
	ptr  uintptr
	len  int
	kind reflect.Kind
}

type decodeSourceCacheEntry struct {
	source   any
	requires bool
}

// Snapshot is an immutable configuration snapshot or subsection.
type Snapshot struct {
	value any
}

// NewSnapshot creates a snapshot backed by a deep-cloned value.
func NewSnapshot(value any) Snapshot {
	return Snapshot{value: configtree.NormalizeValue(value)}
}

// Section returns a nested immutable snapshot.
func (s Snapshot) Section(path ...string) Snapshot {
	if len(path) == 0 {
		return s
	}
	return Snapshot{value: lookupRaw(s.value, path...)}
}

// Decode decodes the snapshot into the target value.
func (s Snapshot) Decode(target any) error {
	return decodeInto(s.value, target)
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

func decodeInto(src, target any) error {
	value := reflect.ValueOf(target)
	if !value.IsValid() || value.Kind() != reflect.Pointer || value.IsNil() {
		return errors.New("decode target must be a non-nil pointer")
	}
	elem := value.Elem()
	if src == nil {
		if elem.Kind() == reflect.Struct {
			return applyDefaults(target)
		}
		return nil
	}
	if decodeTargetRequiresClone(reflect.TypeOf(target)) ||
		decodeSourceRequiresClone(reflect.ValueOf(src)) {
		src = configtree.NormalizeValue(src)
	}

	switch src.(type) {
	case map[string]any, []any:
		var decodeHook mapstructure.DecodeHookFunc
		if decodeTargetUsesHooks(elem.Type()) {
			decodeHook = snapshotDecodeHook
		}
		cfg := mapstructure.DecoderConfig{
			DecodeHook: decodeHook,
			Result:     target,
		}
		decoder, err := mapstructure.NewDecoder(&cfg)
		if err != nil {
			return err
		}
		if err := decoder.Decode(src); err != nil {
			return err
		}
	default:
		if elem.Kind() == reflect.Struct {
			return fmt.Errorf(
				"config snapshot value type %T cannot decode into struct %s",
				src,
				elem.Type(),
			)
		}
		srcValue := reflect.ValueOf(src)
		switch {
		case srcValue.Type().AssignableTo(elem.Type()):
			elem.Set(srcValue)
		case srcValue.Type().ConvertibleTo(elem.Type()):
			elem.Set(srcValue.Convert(elem.Type()))
		default:
			return fmt.Errorf(
				"config snapshot value type %s is not assignable to %s",
				srcValue.Type(),
				elem.Type(),
			)
		}
	}

	if elem.Kind() == reflect.Struct {
		return applyDefaults(target)
	}
	return nil
}

func decodeTargetRequiresClone(typ reflect.Type) bool {
	if typ == nil {
		return false
	}
	if cached, ok := decodeCloneTargets.Load(typ); ok {
		return cached.(bool)
	}
	result := decodeTargetTypeRequiresClone(typ, map[reflect.Type]bool{})
	decodeCloneTargets.Store(typ, result)
	return result
}

func decodeTargetTypeRequiresClone(typ reflect.Type, visiting map[reflect.Type]bool) bool {
	if typ == nil || visiting[typ] {
		return false
	}
	visiting[typ] = true
	defer delete(visiting, typ)

	switch typ.Kind() {
	case reflect.Interface:
		return true
	case reflect.Array, reflect.Slice:
		return decodeTargetTypeRequiresClone(typ.Elem(), visiting)
	case reflect.Map:
		return decodeTargetTypeRequiresClone(typ.Elem(), visiting)
	case reflect.Pointer:
		return decodeTargetTypeRequiresClone(typ.Elem(), visiting)
	case reflect.Struct:
		for index := range typ.NumField() {
			if decodeTargetTypeRequiresClone(typ.Field(index).Type, visiting) {
				return true
			}
		}
	}
	return false
}

func decodeTargetUsesHooks(typ reflect.Type) bool {
	if typ == nil {
		return false
	}
	if cached, ok := decodeHookTargets.Load(typ); ok {
		return cached.(bool)
	}
	result := decodeHookTargetType(typ, map[reflect.Type]bool{})
	decodeHookTargets.Store(typ, result)
	return result
}

func decodeHookTargetType(typ reflect.Type, visiting map[reflect.Type]bool) bool {
	if typ == nil || visiting[typ] {
		return false
	}
	visiting[typ] = true
	defer delete(visiting, typ)

	if typ == durationType || typ.Implements(textUnmarshalerType) {
		return true
	}
	if typ.Kind() != reflect.Pointer &&
		reflect.PointerTo(typ).Implements(textUnmarshalerType) {
		return true
	}
	switch typ.Kind() {
	case reflect.Array, reflect.Slice:
		return decodeHookTargetType(typ.Elem(), visiting)
	case reflect.Map:
		return decodeHookTargetType(typ.Key(), visiting) ||
			decodeHookTargetType(typ.Elem(), visiting)
	case reflect.Pointer:
		return decodeHookTargetType(typ.Elem(), visiting)
	case reflect.Struct:
		for index := range typ.NumField() {
			if decodeHookTargetType(typ.Field(index).Type, visiting) {
				return true
			}
		}
	}
	return false
}

func decodeSourceRequiresClone(value reflect.Value) bool {
	key, cacheable := decodeSourceCacheKey(value)
	if cacheable {
		if cached, ok := decodeSourceCloneCache.Load(key); ok {
			return cached.(decodeSourceCacheEntry).requires
		}
	}

	result := decodeSourceValueRequiresClone(value, map[decodeSourceKey]struct{}{})
	if !cacheable || decodeSourceCloneCacheSize.Load() >= 4096 {
		return result
	}
	actual, loaded := decodeSourceCloneCache.LoadOrStore(key, decodeSourceCacheEntry{
		source:   value.Interface(),
		requires: result,
	})
	if !loaded {
		decodeSourceCloneCacheSize.Add(1)
	}
	return actual.(decodeSourceCacheEntry).requires
}

func decodeSourceCacheKey(value reflect.Value) (decodeSourceKey, bool) {
	if !value.IsValid() || (value.Kind() != reflect.Map && value.Kind() != reflect.Slice) {
		return decodeSourceKey{}, false
	}
	ptr := uintptr(value.UnsafePointer())
	if ptr == 0 {
		return decodeSourceKey{}, false
	}
	return decodeSourceKey{
		typ:  value.Type(),
		ptr:  ptr,
		len:  value.Len(),
		kind: value.Kind(),
	}, true
}

func decodeSourceValueRequiresClone(
	value reflect.Value,
	visiting map[decodeSourceKey]struct{},
) bool {
	if !value.IsValid() {
		return false
	}
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return false
		}
		return decodeSourceValueRequiresClone(value.Elem(), visiting)
	case reflect.Pointer, reflect.Struct:
		return true
	case reflect.Map, reflect.Slice, reflect.Array:
	default:
		return false
	}

	key := decodeSourceKey{typ: value.Type(), kind: value.Kind()}
	if value.Kind() != reflect.Array {
		key.ptr = uintptr(value.UnsafePointer())
		key.len = value.Len()
	}
	if key.ptr != 0 {
		if _, ok := visiting[key]; ok {
			return true
		}
		visiting[key] = struct{}{}
		defer delete(visiting, key)
	}

	switch value.Kind() {
	case reflect.Map:
		iter := value.MapRange()
		for iter.Next() {
			if decodeSourceValueRequiresClone(iter.Value(), visiting) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for index := 0; index < value.Len(); index++ {
			if decodeSourceValueRequiresClone(value.Index(index), visiting) {
				return true
			}
		}
	}
	return false
}

func applyDefaults(target any) error {
	if !hasDefaultBehavior(reflect.TypeOf(target)) {
		return nil
	}
	return defaults.Set(target)
}

func hasDefaultBehavior(typ reflect.Type) bool {
	if typ == nil {
		return false
	}
	if cached, ok := defaultableTypes.Load(typ); ok {
		return cached.(bool)
	}
	result := defaultBehavior(typ, map[reflect.Type]bool{})
	defaultableTypes.Store(typ, result)
	return result
}

func defaultBehavior(typ reflect.Type, visiting map[reflect.Type]bool) bool {
	if typ == nil {
		return false
	}
	if visiting[typ] {
		return false
	}
	visiting[typ] = true
	defer delete(visiting, typ)

	for typ.Kind() == reflect.Pointer {
		if typ.Implements(setterType) {
			return true
		}
		typ = typ.Elem()
		if typ == nil {
			return false
		}
	}
	if typ.Kind() != reflect.Struct {
		switch typ.Kind() {
		case reflect.Array, reflect.Slice, reflect.Map:
			return defaultBehavior(typ.Elem(), visiting)
		default:
			return false
		}
	}
	if typ.Implements(setterType) || reflect.PointerTo(typ).Implements(setterType) {
		return true
	}
	for index := range typ.NumField() {
		field := typ.Field(index)
		tag, tagged := field.Tag.Lookup("default")
		if tagged && tag != "-" {
			return true
		}
		if defaultBehavior(field.Type, visiting) {
			return true
		}
	}
	return false
}

// Lookup returns a deep-cloned value from the given path.
func Lookup(value any, path ...string) any {
	return configtree.NormalizeValue(lookupRaw(value, path...))
}

func lookupRaw(value any, path ...string) any {
	current := value
	for _, segment := range path {
		values, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = values[segment]
	}
	return current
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
