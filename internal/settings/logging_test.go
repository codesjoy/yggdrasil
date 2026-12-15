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

package settings

import (
	"testing"

	"github.com/codesjoy/yggdrasil/v3/capabilities"
	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/stretchr/testify/require"
)

func TestLoggingOutputsCompile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		logging map[string]any
		invalid bool
	}{
		{"default", map[string]any{}, false},
		{"empty", map[string]any{"outputs": []any{}}, true},
		{"mixed", map[string]any{"outputs": []any{map[string]any{"type": "json"}}, "handlers": map[string]any{}}, true},
		{"mixed-writers", map[string]any{"outputs": []any{map[string]any{"type": "json"}}, "writers": map[string]any{}}, true},
		{"unknown", map[string]any{"outputs": []any{map[string]any{"type": "wrong"}}}, true},
		{"missing-provider", map[string]any{"outputs": []any{map[string]any{"type": "otel"}}}, true},
		{"duplicate-otel", map[string]any{"outputs": []any{map[string]any{"type": "otel", "provider": "one"}, map[string]any{"type": "otel", "provider": "one"}}}, true},
		{"bad-global-level", map[string]any{"level": "wrong"}, true},
		{"bad-output-level", map[string]any{"outputs": []any{map[string]any{"type": "json", "level": "wrong"}}}, true},
		{"only-otel", map[string]any{"outputs": []any{map[string]any{"type": "otel", "provider": "otlp"}}}, false},
		{"file", map[string]any{"level": "warn", "outputs": []any{map[string]any{"type": "json", "writer": map[string]any{"type": "file", "filename": "app.jsonl"}}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var root Root
			require.NoError(
				t,
				config.NewSnapshot(map[string]any{"yggdrasil": map[string]any{"observability": map[string]any{"logging": tc.logging}}}).
					Decode(&root),
			)
			compiled, err := Compile(root)
			if tc.invalid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.name == "only-otel" {
				require.Empty(t, compiled.Logging.Handlers)
				require.Empty(t, compiled.Logging.Writers)
				require.Equal(
					t,
					[]string{"otlp"},
					compiled.DeclaredCapabilityBindings[capabilities.LoggerProviderSpec.Name],
				)
				require.Empty(t, compiled.CapabilityBindings[capabilities.LoggerHandlerSpec.Name])
			}
			if tc.name == "file" {
				require.Equal(
					t,
					"app.jsonl",
					compiled.Logging.Writers["output-0"].Config["filename"],
				)
				require.Equal(t, "warn", compiled.Logging.Handlers["output-0"].Config["level"])
			}
		})
	}
}
