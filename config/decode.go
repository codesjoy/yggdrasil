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
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/creasty/defaults"
	"github.com/mitchellh/mapstructure"

	"github.com/codesjoy/yggdrasil/v3/internal/configtree"
)

var setterType = reflect.TypeOf((*defaults.Setter)(nil)).Elem()

var textUnmarshalerType = reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()

var durationType = reflect.TypeOf(time.Duration(0))

var snapshotDecodeHook = mapstructure.ComposeDecodeHookFunc(
	mapstructure.TextUnmarshallerHookFunc(),
	mapstructure.StringToTimeDurationHookFunc(),
)

// Only type information is shared across snapshots. Source objects must be
// collectible as soon as the last reader releases the corresponding snapshot.
var decodeTypes sync.Map // map[reflect.Type]decodeMetadata

type decodeMetadata struct {
	interfaces bool
	hooks      bool
	defaults   bool
}

func metadataFor(typ reflect.Type) decodeMetadata {
	if value, ok := decodeTypes.Load(typ); ok {
		return value.(decodeMetadata)
	}
	var meta decodeMetadata
	meta.inspect(typ, make(map[reflect.Type]bool))
	decodeTypes.Store(typ, meta)
	return meta
}

func (m *decodeMetadata) inspect(t reflect.Type, seen map[reflect.Type]bool) {
	if seen[t] {
		return
	}
	seen[t] = true
	if t == durationType || t.Implements(textUnmarshalerType) ||
		reflect.PointerTo(t).Implements(textUnmarshalerType) {
		m.hooks = true
	}
	if t.Implements(setterType) || reflect.PointerTo(t).Implements(setterType) {
		m.defaults = true
	}
	switch t.Kind() {
	case reflect.Interface:
		m.interfaces = true
	case reflect.Map:
		m.inspect(t.Key(), seen)
		m.inspect(t.Elem(), seen)
	case reflect.Array, reflect.Slice, reflect.Pointer:
		m.inspect(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			if tag, ok := f.Tag.Lookup("default"); ok && tag != "-" {
				m.defaults = true
			}
			m.inspect(f.Type, seen)
		}
	}
}

// Decode writes a detached value into a non-nil pointer, applying struct defaults.
func (s Snapshot) Decode(target any) error {
	v := reflect.ValueOf(target)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return errors.New("decode target must be a non-nil pointer")
	}
	dst := v.Elem()
	switch src := s.value.(type) {
	case nil:
		if dst.Kind() == reflect.Struct && metadataFor(dst.Type()).defaults {
			return defaults.Set(target)
		}
		return nil
	case map[string]any, []any:
		// Direct copies preserve repeated references and cycles in untyped trees.
		kind := dst.Kind()
		if (kind == reflect.Map || kind == reflect.Slice || kind == reflect.Interface) &&
			dst.IsNil() &&
			reflect.TypeOf(src).AssignableTo(dst.Type()) {
			dst.Set(reflect.ValueOf(s.Value()))
			return nil
		}
		meta := metadataFor(dst.Type())
		// mapstructure builds ordinary containers but can assign interface or
		// already-typed values directly, including references inside structs.
		if s.typed || meta.interfaces {
			src = configtree.NormalizeValue(src)
		}
		cfg := mapstructure.DecoderConfig{Result: target}
		if meta.hooks {
			cfg.DecodeHook = snapshotDecodeHook
		}
		decoder, err := mapstructure.NewDecoder(&cfg)
		if err != nil {
			return err
		}
		if err = decoder.Decode(src); err != nil {
			return err
		}
		if dst.Kind() == reflect.Struct && meta.defaults {
			return defaults.Set(target)
		}
		return nil
	default:
		return s.assign(dst, target)
	}
}

func (s Snapshot) assign(dst reflect.Value, target any) error {
	src := reflect.ValueOf(s.value)
	switch src.Kind() {
	case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Array, reflect.Struct:
		src = reflect.ValueOf(configtree.NormalizeValue(s.value))
	}
	switch {
	case src.Type().AssignableTo(dst.Type()):
		dst.Set(src)
	case dst.Kind() == reflect.Struct:
		return fmt.Errorf(
			"config snapshot value type %T cannot decode into struct %s",
			s.value,
			dst.Type(),
		)
	case src.Type().ConvertibleTo(dst.Type()):
		dst.Set(src.Convert(dst.Type()))
	default:
		return fmt.Errorf(
			"config snapshot value type %s is not assignable to %s",
			src.Type(),
			dst.Type(),
		)
	}
	if dst.Kind() == reflect.Struct && metadataFor(dst.Type()).defaults {
		return defaults.Set(target)
	}
	return nil
}
