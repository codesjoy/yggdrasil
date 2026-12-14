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
	"fmt"
	"reflect"
	"testing"
)

type sealBenchmarkModule struct {
	name         string
	capabilities []Capability
}

func (m sealBenchmarkModule) Name() string { return m.name }

func (m sealBenchmarkModule) Capabilities() []Capability {
	return m.capabilities
}

func BenchmarkHubSeal500Modules(b *testing.B) {
	const moduleCount = 500
	spec := CapabilitySpec{
		Name:        "benchmark.capability",
		Cardinality: Many,
		Type:        reflect.TypeFor[struct{}](),
	}
	modules := make([]Module, moduleCount)
	for index := range modules {
		modules[index] = sealBenchmarkModule{
			name: fmt.Sprintf("benchmark.module.%03d", index),
			capabilities: []Capability{{
				Spec:  spec,
				Name:  fmt.Sprintf("benchmark.provider.%03d", index),
				Value: struct{}{},
			}},
		}
	}

	b.ReportAllocs()
	for range b.N {
		b.StopTimer()
		hub := NewHub()
		for _, mod := range modules {
			if err := hub.Use(mod); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		if err := hub.Seal(); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
	}
}
