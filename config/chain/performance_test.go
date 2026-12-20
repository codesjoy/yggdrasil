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
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/config/source"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
)

func BenchmarkStartup(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "config.yaml")
	registry := NewRegistry()
	registry.Register("memory", func(SourceSpec) (source.Source, config.Priority, error) {
		return memory.NewSource(
			"runtime",
			map[string]any{"enabled": true},
		), config.PriorityRemote, nil
	})
	loader := NewLoader(registry)
	for _, scenario := range []string{"single", "files", "mixed"} {
		b.Run(scenario, func(b *testing.B) {
			text := "app: {name: demo}\n"
			if scenario != "single" {
				text += "yggdrasil:\n  config:\n    sources:\n"
				for i := range 4 {
					file := filepath.Join(dir, fmt.Sprintf("extra-%d.yaml", i))
					if err := os.WriteFile(
						file,
						[]byte(fmt.Sprintf("entry%d: true\n", i)),
						0o600,
					); err != nil {
						b.Fatal(err)
					}
					text += "      - kind: file\n        config: {path: " + file + "}\n"
				}
				if scenario == "mixed" {
					text += "      - kind: memory\n"
				}
			}
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				m := config.NewManager()
				if _, _, err := loader.LoadFile(m, path, true); err != nil {
					b.Fatal(err)
				}
				if err := m.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
