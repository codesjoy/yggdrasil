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

package module

import (
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// moduleDependencyErrors
// ---------------------------------------------------------------------------

func TestModuleDependencyErrors_Matching(t *testing.T) {
	all := []string{
		`module "a" depends on missing module "x"`,
		`module "b" depends on missing module "y"`,
		`module "a" depends on missing module "z"`,
	}
	result := moduleDependencyErrors("a", all)
	require.Len(t, result, 2)
	require.Contains(t, result[0], `module "a"`)
	require.Contains(t, result[1], `module "a"`)
}

func TestModuleDependencyErrors_NoMatch(t *testing.T) {
	all := []string{
		`module "b" depends on missing module "y"`,
	}
	result := moduleDependencyErrors("a", all)
	require.Empty(t, result)
}

func TestModuleDependencyErrors_EmptyInput(t *testing.T) {
	result := moduleDependencyErrors("a", nil)
	require.Empty(t, result)
}

// ---------------------------------------------------------------------------
// capabilityConflictsForSpec
// ---------------------------------------------------------------------------

func TestCapabilityConflictsForSpec_Matching(t *testing.T) {
	all := []string{
		`capability "foo" has duplicate provider name "bar"`,
		`capability "baz" cardinality mismatch`,
		`capability "foo" allows at most one provider`,
	}
	result := capabilityConflictsForSpec("foo", all)
	require.Len(t, result, 2)
}

func TestCapabilityConflictsForSpec_NoMatch(t *testing.T) {
	all := []string{
		`capability "baz" cardinality mismatch`,
	}
	result := capabilityConflictsForSpec("foo", all)
	require.Empty(t, result)
}

func TestCapabilityConflictsForSpec_EmptyInput(t *testing.T) {
	result := capabilityConflictsForSpec("foo", nil)
	require.Empty(t, result)
}

// ---------------------------------------------------------------------------
// Diagnostics with ReloadReporter module
// ---------------------------------------------------------------------------

func TestDiagnostics_ModulesIncludesReloadReporter(t *testing.T) {
	m := &reloadReporterModule{
		name:  "reporter-mod",
		state: ReloadState{Phase: ReloadPhaseRollback},
	}
	h := NewHub()
	require.NoError(t, h.Use(m))
	require.NoError(t, h.Seal())

	diag := h.Diagnostics()
	require.Len(t, diag.Modules, 1)
	require.Equal(t, "rollback", diag.Modules[0].ReloadPhase)
	require.Equal(t, "reporter-mod", diag.Modules[0].Name)
}

// ---------------------------------------------------------------------------
// Diagnostics: bindings with requested but no capability provider
// ---------------------------------------------------------------------------

func TestDiagnostics_BindingsWithRequestedButNoCapabilityProviders(t *testing.T) {
	h := NewHub()
	require.NoError(t, h.Use(&testModule{name: "a"}))
	require.NoError(t, h.Seal())

	h.SetCapabilityBindings(map[string][]string{
		"missing.spec": {"provider-x"},
	})

	diag := h.Diagnostics()
	require.Len(t, diag.Bindings, 1)
	require.Equal(t, "missing.spec", diag.Bindings[0].Spec)
	require.Equal(t, []string{"provider-x"}, diag.Bindings[0].Requested)
	require.Empty(t, diag.Bindings[0].Resolved)
	require.Equal(t, []string{"provider-x"}, diag.Bindings[0].Missing)
}

type reentrantReloadReporter struct {
	hub   *Hub
	calls atomic.Int32
}

func (m *reentrantReloadReporter) Name() string { return "reentrant-reporter" }

func (m *reentrantReloadReporter) ReloadState() ReloadState {
	m.calls.Add(1)
	m.hub.MarkRestartRequired(m.Name())
	return ReloadState{Phase: ReloadPhaseIdle}
}

func TestDiagnostics_DoesNotCallModulesWhileHubIsLocked(t *testing.T) {
	reporter := &reentrantReloadReporter{}
	h := NewHub()
	reporter.hub = h
	require.NoError(t, h.Use(reporter))
	require.NoError(t, h.Seal())

	done := make(chan Diagnostics, 1)
	go func() {
		done <- h.Diagnostics()
	}()

	select {
	case diag := <-done:
		require.Len(t, diag.Modules, 1)
		require.Equal(t, "idle", diag.Modules[0].ReloadPhase)
	case <-time.After(2 * time.Second):
		t.Fatal("Diagnostics deadlocked while invoking a module callback")
	}
	require.Equal(t, int32(1), reporter.calls.Load())
	require.True(t, h.ReloadState().RestartRequired)
}

func TestDiagnosticsDependencyCycleBelongsToEachMember(t *testing.T) {
	h := NewHub()
	require.NoError(t, h.Use(
		&testModule{name: "a", deps: []string{"b"}},
		&testModule{name: "b", deps: []string{"a"}},
		&testModule{name: "aa"},
	))
	require.Error(t, h.Seal())
	diag := h.Diagnostics()
	require.Len(t, diag.Modules, 3)
	for _, item := range diag.Modules {
		if item.Name == "aa" {
			require.Empty(t, item.DependencyErrors)
		} else {
			require.Len(t, item.DependencyErrors, 1)
			require.Contains(t, item.DependencyErrors[0], "cycle detected")
		}
	}
}

type diagnosticCapabilityModule struct {
	name       string
	capability Capability
}

func (m diagnosticCapabilityModule) Name() string { return m.name }
func (m diagnosticCapabilityModule) Capabilities() []Capability {
	return []Capability{m.capability}
}

func TestDiagnosticsTypeConflictHasStructuredOwnership(t *testing.T) {
	h := NewHub()
	spec := CapabilitySpec{Name: "typed.cap", Cardinality: Many, Type: reflect.TypeFor[string]()}
	require.NoError(t, h.Use(
		diagnosticCapabilityModule{
			name:       "provider",
			capability: Capability{Spec: spec, Value: "ok"},
		},
		diagnosticCapabilityModule{name: "invalid", capability: Capability{Spec: spec, Value: 42}},
		diagnosticCapabilityModule{name: "provider.extra", capability: Capability{
			Spec: CapabilitySpec{
				Name:        "typed.cap.extra",
				Cardinality: Many,
				Type:        reflect.TypeFor[string](),
			},
			Value: "ok",
		}},
	))
	require.Error(t, h.Seal())
	diag := h.Diagnostics()
	for _, item := range diag.Modules {
		if item.Name == "provider.extra" {
			require.Empty(t, item.CapabilityConflicts)
		} else {
			require.Len(t, item.CapabilityConflicts, 1)
		}
	}
	for _, item := range diag.Capabilities {
		if item.Spec == spec.Name {
			require.Len(t, item.Conflicts, 1)
			require.Contains(t, item.Conflicts[0], "value type")
		} else {
			require.Empty(t, item.Conflicts)
		}
	}
}
