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

package assembly

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/codesjoy/yggdrasil/v3/internal/settings"
	"github.com/codesjoy/yggdrasil/v3/observability/logger"
)

func TestCloneResolvedPreservesTypedPayloadAndIsolation(t *testing.T) {
	type payload struct {
		Values map[string][]int64
		Count  *uint64
	}
	count := uint64(1<<63 + 7)
	value := &payload{Values: map[string][]int64{"values": {1, 2}}, Count: &count}
	input := settings.Resolved{
		Logging: logger.Settings{Handlers: map[string]logger.HandlerSpec{
			"default": {Type: "text"},
		}},
		Transports: settings.ResolvedTransports{
			SecurityProfiles: map[string]settings.SecurityProfileSpec{
				"typed": {Type: "test", Config: map[string]any{
					"first": value, "second": value, "large": count,
				}},
			},
		},
		CapabilityBindings: map[string][]string{"test": {"original"}},
	}
	clone, err := cloneResolved(input)
	require.NoError(t, err)
	config := clone.Transports.SecurityProfiles["typed"].Config
	require.IsType(t, uint64(0), config["large"])
	require.Equal(t, count, config["large"])
	copied := config["first"].(*payload)
	require.NotSame(t, value, copied)
	require.Same(t, copied, config["second"])
	copied.Values["values"][0] = 9
	*copied.Count = 3
	clone.CapabilityBindings["test"][0] = "changed"
	clone.Logging.Handlers["default"] = logger.HandlerSpec{Type: "json"}
	require.Equal(t, int64(1), value.Values["values"][0])
	require.Equal(t, uint64(1<<63+7), count)
	require.Equal(t, "original", input.CapabilityBindings["test"][0])
	require.Equal(t, "text", input.Logging.Handlers["default"].Type)
	require.Nil(t, clone.Transports.Rest)
}
