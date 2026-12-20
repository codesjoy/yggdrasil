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
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/config/source"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
)

type failingSource struct {
	err error
}

func (s *failingSource) Kind() string { return "failing" }
func (s *failingSource) Name() string { return "failing" }
func (s *failingSource) Read() (source.Data, error) {
	return nil, s.err
}
func (s *failingSource) Close() error { return nil }

func TestLoaderLoadFileValidationAndMissingFile(t *testing.T) {
	loader := NewLoader(nil)
	manager := config.NewManager()

	_, _, err := loader.LoadFile(manager, "", true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "path is empty")

	missing := filepath.Join(t.TempDir(), "missing.yaml")
	loaded, ok, err := loader.LoadFile(manager, missing, false)
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, loaded)

	_, _, err = loader.LoadFile(manager, missing, true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found")
}

func TestLoaderLoadFileSuccessAndDisabledSourceSkipped(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	overridePath := filepath.Join(dir, "override.yaml")

	require.NoError(t, os.WriteFile(overridePath, []byte("app:\n  name: override\n"), 0o600))
	require.NoError(t, os.WriteFile(configPath, []byte(
		"app:\n  name: base\n"+
			"yggdrasil:\n"+
			"  config:\n"+
			"    allow_file_override: true\n"+
			"    sources:\n"+
			"      - kind: file\n"+
			"        config:\n"+
			"          path: "+overridePath+"\n"+
			"      - kind: env\n"+
			"        enabled: false\n"+
			"        config:\n"+
			"          prefixes: [APP]\n",
	), 0o600))

	loader := NewLoader(nil)
	manager := config.NewManager()
	loaded, ok, err := loader.LoadFile(manager, configPath, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, loaded, 2) // config file + one enabled source

	var out struct {
		Name string `mapstructure:"name"`
	}
	require.NoError(t, manager.Section("app").Decode(&out))
	require.Equal(t, "override", out.Name)
}

func TestLoaderContextBuilderReadsBaseSnapshot(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	require.NoError(t, os.WriteFile(configPath, []byte(
		"bootstrap:\n  source_name: dynamic\n"+
			"app:\n  name: base\n"+
			"yggdrasil:\n"+
			"  config:\n"+
			"    sources:\n"+
			"      - kind: custom\n"+
			"        config:\n"+
			"          value: remote\n",
	), 0o600))

	registry := NewRegistry()
	registry.RegisterContext(
		"custom",
		func(ctx BuildContext, spec SourceSpec) (source.Source, config.Priority, error) {
			var bootstrap struct {
				SourceName string `mapstructure:"source_name"`
			}
			if err := ctx.Snapshot.Section("bootstrap").Decode(&bootstrap); err != nil {
				return nil, 0, err
			}
			return memory.NewSource(bootstrap.SourceName, map[string]any{
				"app": map[string]any{"name": spec.Config["value"]},
			}), config.PriorityRemote, nil
		},
	)

	manager := config.NewManager()
	loaded, ok, err := NewLoader(registry).LoadFile(manager, configPath, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, loaded, 2)

	var out struct {
		Name string `mapstructure:"name"`
	}
	require.NoError(t, manager.Section("app").Decode(&out))
	require.Equal(t, "remote", out.Name)
}

func TestLoaderLoadFileBuildAndLoadErrors(t *testing.T) {
	buildErrRegistry := NewRegistry()
	buildErrRegistry.Register(
		"custom",
		func(spec SourceSpec) (source.Source, config.Priority, error) {
			return nil, 0, errors.New("build failed")
		},
	)
	loader := NewLoader(buildErrRegistry)
	manager := config.NewManager()

	dir := t.TempDir()
	buildErrPath := filepath.Join(dir, "build.yaml")
	require.NoError(t, os.WriteFile(buildErrPath, []byte(
		"yggdrasil:\n"+
			"  config:\n"+
			"    sources:\n"+
			"      - kind: custom\n",
	), 0o600))

	_, _, err := loader.LoadFile(manager, buildErrPath, true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "config source[0]")
	require.Contains(t, err.Error(), "build failed")

	loadErrRegistry := NewRegistry()
	loadErrRegistry.Register(
		"custom",
		func(spec SourceSpec) (source.Source, config.Priority, error) {
			return &failingSource{err: errors.New("read failed")}, config.PriorityFile, nil
		},
	)
	loader = NewLoader(loadErrRegistry)

	loadErrPath := filepath.Join(dir, "load.yaml")
	require.NoError(t, os.WriteFile(loadErrPath, []byte(
		"yggdrasil:\n"+
			"  config:\n"+
			"    sources:\n"+
			"      - kind: custom\n",
	), 0o600))

	_, _, err = loader.LoadFile(config.NewManager(), loadErrPath, true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "config source[0]")
	require.Contains(t, err.Error(), "read failed")
}

func TestStageSourcesRejectsTypedNil(t *testing.T) {
	buildErr := errors.New("build failed")
	for _, wantErr := range []error{nil, buildErr} {
		m := config.NewManager()
		registry := NewRegistry()
		registry.Register("custom", func(SourceSpec) (source.Source, config.Priority, error) {
			return (*failingSource)(nil), config.PriorityFile, wantErr
		})
		err := m.LoadBatch(t.Context(), func(batch *config.Batch) error {
			_, err := NewLoader(registry).StageSources(batch, []SourceSpec{{Kind: "custom"}}, "")
			return err
		})
		if wantErr == nil {
			require.ErrorContains(t, err, "config source is nil")
		} else {
			require.ErrorIs(t, err, wantErr)
		}
		require.NoError(t, m.Close())
	}
}

func TestFileOverridePolicyAndDuplicateNames(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.yaml")
	child := filepath.Join(dir, "next.yaml")
	require.NoError(t, os.WriteFile(child, []byte("app: {name: other}"), 0o600))
	for _, tc := range []struct {
		name, setting, expected string
		options                 []config.ManagerOption
	}{
		{"default", "", "app.name", nil},
		{"first file opts in", "allow_file_override: true", "", nil},
		{
			"explicit enable", "allow_file_override: false", "",
			[]config.ManagerOption{config.WithFileOverride(true)},
		},
		{
			"explicit disable", "allow_file_override: true", "app.name",
			[]config.ManagerOption{config.WithFileOverride(false)},
		},
		{"invalid", "allow_file_override: maybe", "boolean", nil},
		{"duplicate name", "allow_file_override: true", "duplicate file layer", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := config.NewManagerWithOptions(tc.options...)
			defer m.Close()
			entry := "      - kind: file\n        name: second\n        config: {path: " + child + "}\n"
			if tc.name == "duplicate name" {
				entry += entry
			}
			text := "app: {name: base}\nyggdrasil:\n  config:\n    " + tc.setting +
				"\n    sources:\n" + entry
			require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
			sources, loaded, err := NewLoader(nil).LoadFile(m, path, true)
			if tc.expected != "" {
				require.ErrorContains(t, err, tc.expected)
				require.False(t, loaded)
				require.Nil(t, sources)
				require.Empty(t, m.Snapshot().Map())
				return
			}
			require.NoError(t, err)
			require.True(t, loaded)
			require.Equal(t, "other", m.Section("app", "name").Value())
		})
	}
}

func TestBuildersSeeOnlyPrecedingCandidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`yggdrasil:
  config:
    sources: [{kind: first}, {kind: second}]
`), 0o600))
	m := config.NewManager()
	defer m.Close()
	reg := NewRegistry()
	reg.Register("first", func(SourceSpec) (source.Source, config.Priority, error) {
		return memory.NewSource(
			"first",
			map[string]any{
				"first": true,
				"yggdrasil": map[string]any{
					"config": map[string]any{
						"sources": []any{map[string]any{"kind": "not-recursive"}},
					},
				},
			},
		), config.PriorityRemote, nil
	})
	reg.RegisterContext(
		"second",
		func(ctx BuildContext, _ SourceSpec) (source.Source, config.Priority, error) {
			require.Equal(t, true, ctx.Snapshot.Section("first").Value())
			require.Empty(t, m.Snapshot().Map())
			return nil, config.PriorityRemote, nil
		},
	)
	events := 0
	m.Watch(nil, func(config.Snapshot) { events++ })
	loader := NewLoader(reg)
	_, _, err := loader.LoadFile(m, path, true)
	require.ErrorContains(t, err, "source is nil")
	require.Equal(t, 1, events)
	require.Empty(t, m.Snapshot().Map())
	reg.Register("second", func(SourceSpec) (source.Source, config.Priority, error) {
		return memory.NewSource(
			"second",
			map[string]any{"second": true},
		), config.PriorityRemote, nil
	})
	loaded, ok, err := loader.LoadFile(m, path, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, loaded, 3)
	require.Equal(t, 2, events)
}
