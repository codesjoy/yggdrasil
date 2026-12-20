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
	"fmt"
	"maps"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
)

func wideData(size, offset int) map[string]any {
	out := make(map[string]any, size)
	for i := range size {
		out[strconv.Itoa(i+offset)] = i
	}
	return out
}

func BenchmarkMergeWide(b *testing.B) {
	for _, size := range []int{100, 1000, 10000} {
		for _, overlap := range []int{0, 50, 100} {
			b.Run(fmt.Sprintf("keys=%d/overlap=%d", size, overlap), func(b *testing.B) {
				m := NewManager()
				m.order = []string{"low", "high"}
				m.layers["low"] = layer{name: "low", order: 1, data: wideData(size, 0)}
				m.layers["high"] = layer{
					name:  "high",
					order: 2,
					data:  wideData(size, size*(100-overlap)/100),
				}
				for b.Loop() {
					benchmarkSnapshotSink = m.mergedSnapshot().value
				}
			})
		}
	}
}

func BenchmarkMergeLayers(b *testing.B) {
	for _, count := range []int{1, 5, 20} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			m := NewManager()
			for i := range count {
				name := strconv.Itoa(i)
				m.order = append(m.order, name)
				m.layers[name] = layer{name: name, order: uint64(i + 1), data: wideData(100, i*20)}
			}
			for b.Loop() {
				benchmarkSnapshotSink = m.mergedSnapshot().value
			}
		})
	}
}

func BenchmarkLayerUpdate(b *testing.B) {
	for _, change := range []string{"none", "one", "all"} {
		for _, count := range []int{0, 1, 100, 1000} {
			b.Run(fmt.Sprintf("%s/watchers=%d", change, count), func(b *testing.B) {
				m := NewManager()
				m.order = []string{"live"}
				a := wideData(100, 0)
				c := maps.Clone(a)
				switch change {
				case "one":
					c["0"] = -1
				case "all":
					c = wideData(100, 100)
				}
				m.layers["live"] = layer{name: "live", watchID: 1, data: a}
				for range count {
					m.Watch([]string{"0"}, func(s Snapshot) { benchmarkManagerSnapshotSink = s })
				}
				for b.Loop() {
					items, err := m.updateLayer("live", 1, c, false)
					if err != nil {
						b.Fatal(err)
					}
					m.dispatch(items)
					a, c = c, a
				}
			})
		}
	}
}

func BenchmarkSnapshotRead(b *testing.B) {
	m := NewManager()
	if err := m.LoadLayer(
		"base",
		PriorityFile,
		memory.NewSource("base", benchmarkLayerData(1)),
	); err != nil {
		b.Fatal(err)
	}
	b.Run("root", func(b *testing.B) {
		for b.Loop() {
			benchmarkManagerSnapshotSink = m.Snapshot()
		}
	})
	b.Run("section", func(b *testing.B) {
		for b.Loop() {
			benchmarkManagerSnapshotSink = m.Section("service-0", "labels")
		}
	})
}

func BenchmarkDecodeValues(b *testing.B) {
	var number int
	var typed map[string][]int
	var withHooks struct {
		Wait    time.Duration
		Retries int `default:"3"`
	}
	for _, tc := range []struct {
		name        string
		src, target any
	}{
		{"scalar", 42, &number},
		{"typed", map[string][]int{"a": {1, 2, 3}}, &typed},
		{"hooks", map[string]any{"wait": "2s"}, &withHooks},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s := NewSnapshot(tc.src)
			for b.Loop() {
				if err := s.Decode(tc.target); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Run in a fresh process with -benchtime=1x to measure retained heap after GC.
func BenchmarkSnapshotLifetime(b *testing.B) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range b.N {
		for i := range 5000 {
			s := NewSnapshot(map[string]any{"port": i, "payload": make([]byte, 1024)})
			var dst benchmarkSnapshotConfig
			if err := s.Decode(&dst); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.StopTimer()
	runtime.GC()
	runtime.ReadMemStats(&after)
	b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)), "live-B")
}
