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

import (
	"fmt"
	"maps"
	"reflect"
	"sync"
	"unsafe"
)

// NormalizeValue recursively normalizes nested map types and deep-clones structured values.
func NormalizeValue(v any) any {
	switch v.(type) {
	case nil,
		bool,
		string,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		float32, float64,
		complex64, complex128:
		return v
	}
	return newCloneState().normalizeAny(v)
}

// NormalizeMap recursively normalizes nested values and returns a deep clone.
func NormalizeMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	return newCloneState().normalizeAny(src).(map[string]any)
}

// NormalizeSnapshot clones a tree and reports whether decoding could copy a
// typed reference by assignment. The flag travels with the immutable tree.
func NormalizeSnapshot(v any) (any, bool) {
	s := newCloneState()
	out := s.normalizeAny(v)
	return out, s.typed
}

type cloneKey struct {
	typ reflect.Type
	ptr uintptr
	len int
	cap int
}

type cloneState struct {
	objects map[cloneKey]reflect.Value
	typed   bool
}

var structCloneFields sync.Map // map[reflect.Type][]int

func mutableFields(typ reflect.Type) []int {
	if cached, ok := structCloneFields.Load(typ); ok {
		return cached.([]int)
	}
	var fields []int
	for index := range typ.NumField() {
		if needsClone(typ.Field(index).Type) {
			fields = append(fields, index)
		}
	}
	cached, _ := structCloneFields.LoadOrStore(typ, fields)
	return cached.([]int)
}

func needsClone(typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return true
	case reflect.Struct:
		return len(mutableFields(typ)) > 0
	case reflect.Array:
		return needsClone(typ.Elem())
	default:
		return false
	}
}

func newCloneState() *cloneState {
	return &cloneState{objects: make(map[cloneKey]reflect.Value)}
}

func (s *cloneState) normalizeAny(v any) any {
	switch v.(type) {
	case nil,
		bool,
		string,
		int,
		int8,
		int16,
		int32,
		int64,
		uint,
		uint8,
		uint16,
		uint32,
		uint64,
		uintptr,
		float32,
		float64,
		complex64,
		complex128:
		return v
	case map[string]any, map[any]any:
		return s.normalizeMap(reflect.ValueOf(v), true).Interface()
	case []any:
		return s.normalizeSlice(reflect.ValueOf(v)).Interface()
	default:
		return s.normalize(reflect.ValueOf(v)).Interface()
	}
}

func (s *cloneState) normalize(value reflect.Value) reflect.Value {
	if !value.IsValid() {
		return value
	}

	switch value.Kind() {
	case reflect.Interface:
		return s.normalizeInterface(value)
	case reflect.Pointer:
		return s.normalizePointer(value)
	case reflect.Map:
		return s.normalizeMap(value, false)
	case reflect.Slice:
		return s.normalizeSlice(value)
	case reflect.Array:
		return s.normalizeArray(value)
	case reflect.Struct:
		return s.normalizeStruct(value)
	default:
		return value
	}
}

func (s *cloneState) normalizeInterface(value reflect.Value) reflect.Value {
	if value.IsNil() {
		return reflect.Zero(value.Type())
	}
	if value.NumMethod() == 0 {
		return reflect.ValueOf(s.normalizeAny(value.Interface()))
	}
	cloned := s.normalize(value.Elem())
	out := reflect.New(value.Type()).Elem()
	out.Set(cloned)
	return out
}

func (s *cloneState) normalizePointer(value reflect.Value) reflect.Value {
	if value.IsNil() {
		return reflect.Zero(value.Type())
	}
	key := objectKey(value)
	if cloned, ok := s.objects[key]; ok {
		return cloned
	}
	s.typed = true
	out := reflect.New(value.Type().Elem())
	s.objects[key] = out
	out.Elem().Set(s.normalize(value.Elem()))
	return out
}

func (s *cloneState) normalizeMap(value reflect.Value, dynamic bool) reflect.Value {
	if value.IsNil() {
		return reflect.Zero(value.Type())
	}
	// Only dynamic positions allow the normalized map type to change. A
	// concrete field such as []map[any]any must retain its declared element type.
	outType := value.Type()
	if dynamic && outType == reflect.TypeFor[map[any]any]() {
		outType = reflect.TypeFor[map[string]any]()
	}
	key := objectKey(value)
	key.typ = outType
	if cloned, ok := s.objects[key]; ok {
		return cloned
	}
	if src, ok := value.Interface().(map[string]any); ok {
		out := make(map[string]any, len(src))
		result := reflect.ValueOf(out)
		s.objects[key] = result
		for k, v := range src {
			out[k] = s.normalizeAny(v)
		}
		return result
	}
	if src, ok := value.Interface().(map[string]string); ok {
		out := maps.Clone(src)
		result := reflect.ValueOf(out)
		s.objects[key] = result
		return result
	}
	out := reflect.MakeMapWithSize(outType, value.Len())
	s.objects[key] = out
	iter := value.MapRange()
	for iter.Next() {
		if outType != value.Type() {
			out.SetMapIndex(
				reflect.ValueOf(fmt.Sprintf("%v", iter.Key().Interface())),
				s.normalize(iter.Value()),
			)
			continue
		}
		out.SetMapIndex(
			s.normalize(iter.Key()),
			s.normalize(iter.Value()),
		)
	}
	return out
}

func (s *cloneState) normalizeSlice(value reflect.Value) reflect.Value {
	if value.IsNil() {
		return reflect.Zero(value.Type())
	}
	key := objectKey(value)
	if cloned, ok := s.objects[key]; ok {
		return cloned
	}
	if src, ok := value.Interface().([]any); ok {
		out := make([]any, len(src))
		result := reflect.ValueOf(out)
		s.objects[key] = result
		for i, v := range src {
			out[i] = s.normalizeAny(v)
		}
		return result
	}
	if !needsClone(value.Type().Elem()) {
		out := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		s.objects[key] = out
		reflect.Copy(out, value)
		return out
	}
	out := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
	s.objects[key] = out
	for index := 0; index < value.Len(); index++ {
		out.Index(index).Set(s.normalize(value.Index(index)))
	}
	return out
}

func (s *cloneState) normalizeArray(value reflect.Value) reflect.Value {
	if !needsClone(value.Type().Elem()) {
		return value
	}
	out := reflect.New(value.Type()).Elem()
	for index := 0; index < value.Len(); index++ {
		out.Index(index).Set(s.normalize(value.Index(index)))
	}
	return out
}

func (s *cloneState) normalizeStruct(value reflect.Value) reflect.Value {
	fields := mutableFields(value.Type())
	if len(fields) == 0 {
		return value
	}
	s.typed = true
	out := reflect.New(value.Type()).Elem()
	out.Set(value)
	for _, index := range fields {
		sourceField := writableField(out.Field(index))
		sourceField.Set(s.normalize(sourceField))
	}
	return out
}

func objectKey(value reflect.Value) cloneKey {
	key := cloneKey{typ: value.Type(), ptr: value.Pointer()}
	if value.Kind() == reflect.Slice {
		key.len = value.Len()
		key.cap = value.Cap()
	}
	return key
}

func writableField(value reflect.Value) reflect.Value {
	if value.CanInterface() && value.CanSet() {
		return value
	}
	//nolint:gosec // Reopens an addressable cloned config field for deep copying.
	address := unsafe.Pointer(value.UnsafeAddr())
	return reflect.NewAt(value.Type(), address).Elem()
}

// MergeMaps recursively overlays src onto dst. Source values replace destination
// values when the types differ.
func MergeMaps(dst, src map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for k, srcVal := range src {
		srcMap, srcIsMap := srcVal.(map[string]any)
		dstMap, dstIsMap := dst[k].(map[string]any)
		if srcIsMap && dstIsMap {
			dst[k] = MergeMaps(dstMap, srcMap)
			continue
		}
		dst[k] = NormalizeValue(srcVal)
	}
	return dst
}
