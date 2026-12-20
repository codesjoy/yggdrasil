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

package chain

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/config/source"
	filesource "github.com/codesjoy/yggdrasil/v3/config/source/file"
)

// Loader loads the main config file and any declared config sources.
type Loader struct {
	registry *Registry
	logger   *slog.Logger
}

// NewLoader creates a config-chain loader.
func NewLoader(registry *Registry) *Loader {
	return NewLoaderWithLogger(registry, slog.Default())
}

// NewLoaderWithLogger uses the supplied logger for optional-file diagnostics.
func NewLoaderWithLogger(registry *Registry, logger *slog.Logger) *Loader {
	if registry == nil {
		registry = NewRegistry()
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Loader{registry: registry, logger: logger}
}

// LoadFile publishes the main file and all declared sources together. On
// success the manager, not the caller, owns the returned sources.
func (l *Loader) LoadFile(
	manager *config.Manager,
	path string,
	explicit bool,
) ([]source.Source, bool, error) {
	if manager == nil {
		return nil, false, errors.New("config manager is nil")
	}
	var result StagedSources
	err := manager.LoadBatch(context.Background(), func(b *config.Batch) error {
		var err error
		result, err = l.StageFile(b, path, explicit)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return result.Sources, len(result.Sources) > 0, nil
}

// StagedSources lists the staged sources and enabled declaration kinds. The
// main file itself is a source, but not a declarative provider dependency.
type StagedSources struct {
	Sources []source.Source
	Kinds   []string
}

// StageFile adds a main file and a single, non-recursive list of declarations
// to the caller's batch. Missing optional files add no sources.
func (l *Loader) StageFile(batch *config.Batch, path string, explicit bool) (StagedSources, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return StagedSources{}, errors.New("config path is empty")
	}
	if !explicit {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			l.logger.Warn(
				"config file not found, fallback to default startup",
				slog.String("path", path),
			)
			return StagedSources{}, nil
		}
	}
	main := filesource.NewSource(path, false)
	if err := batch.LoadMainFile("config:file:"+path, main); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return StagedSources{}, fmt.Errorf("config file %q not found: %w", path, err)
		}
		return StagedSources{}, fmt.Errorf("config file %q: %w", path, err)
	}
	var specs []SourceSpec
	if err := batch.Snapshot().
		Section("yggdrasil", "config", "sources").
		Decode(&specs); err != nil {
		return StagedSources{}, err
	}
	return l.stage(batch, specs, "", StagedSources{Sources: []source.Source{main}})
}

// StageSources stages bootstrap declarations, exposing each preceding load to
// the next builder. The scope disambiguates unnamed layers across declarations.
func (l *Loader) StageSources(
	batch *config.Batch,
	specs []SourceSpec,
	scope string,
) (StagedSources, error) {
	return l.stage(batch, specs, scope, StagedSources{})
}

func (l *Loader) stage(
	batch *config.Batch,
	specs []SourceSpec,
	scope string,
	result StagedSources,
) (StagedSources, error) {
	prefix := "config:"
	if scope != "" {
		prefix += scope + ":"
	}
	for i, spec := range specs {
		if spec.Enabled != nil && !*spec.Enabled {
			continue
		}
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			name = fmt.Sprintf("%s%s:%d", prefix, strings.ToLower(strings.TrimSpace(spec.Kind)), i)
		}
		ctx := BuildContext{Snapshot: batch.Snapshot()}
		src, priority, err := l.registry.BuildWithContext(ctx, spec)
		if err == nil {
			err = batch.LoadLayer(name, priority, src)
		} else if value := reflect.ValueOf(src); value.IsValid() && !nilResource(value) {
			// A builder can return a partially constructed source with its error.
			err = errors.Join(err, src.Close())
		}
		if err != nil {
			return StagedSources{}, fmt.Errorf("config source[%d]: %w", i, err)
		}
		result.Sources = append(result.Sources, src)
		result.Kinds = append(result.Kinds, spec.Kind)
	}
	return result, nil
}

func nilResource(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}
