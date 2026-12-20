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

package bootstrap

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/codesjoy/yggdrasil/v3/config"
)

func TestParseNamedFlagArg(t *testing.T) {
	t.Run("long form --name=value", func(t *testing.T) {
		val, ok := ParseNamedFlagArg(
			[]string{"--yggdrasil-config=/path/to/config.yaml"},
			"yggdrasil-config",
		)
		assert.True(t, ok)
		assert.Equal(t, "/path/to/config.yaml", val)
	})

	t.Run("short form -name value", func(t *testing.T) {
		val, ok := ParseNamedFlagArg(
			[]string{"-yggdrasil-config", "/path/to/config.yaml"},
			"yggdrasil-config",
		)
		assert.True(t, ok)
		assert.Equal(t, "/path/to/config.yaml", val)
	})

	t.Run("long form without value", func(t *testing.T) {
		val, ok := ParseNamedFlagArg([]string{"--yggdrasil-config"}, "yggdrasil-config")
		assert.True(t, ok)
		assert.Equal(t, "", val)
	})

	t.Run("short form without value", func(t *testing.T) {
		val, ok := ParseNamedFlagArg([]string{"-yggdrasil-config"}, "yggdrasil-config")
		assert.True(t, ok)
		assert.Equal(t, "", val)
	})

	t.Run("short form with equals", func(t *testing.T) {
		val, ok := ParseNamedFlagArg([]string{"-yggdrasil-config=/path"}, "yggdrasil-config")
		assert.True(t, ok)
		assert.Equal(t, "/path", val)
	})

	t.Run("not found returns false", func(t *testing.T) {
		val, ok := ParseNamedFlagArg([]string{"--other-flag=value"}, "yggdrasil-config")
		assert.False(t, ok)
		assert.Equal(t, "", val)
	})
}

func TestCompileSnapshot(t *testing.T) {
	resolved, err := CompileSnapshot(
		config.NewSnapshot(map[string]any{"yggdrasil": map[string]any{"mode": "prod"}}),
	)
	require.NoError(t, err)
	require.Equal(t, "prod", resolved.Mode)
	_, err = CompileSnapshot(config.NewSnapshot(map[string]any{"yggdrasil": true}))
	require.Error(t, err)
	_, err = CompileSnapshot(
		config.NewSnapshot(map[string]any{"yggdrasil": map[string]any{"server": true}}),
	)
	require.Error(t, err)
}
