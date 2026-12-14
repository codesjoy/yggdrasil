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

package registry

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type closeRegistry struct {
	testRegistry
	closed atomic.Int32
}

func (r *closeRegistry) Close() error { r.closed.Add(1); return nil }

func TestFailedRegistryBuildClosesUnpublishedValue(t *testing.T) {
	value := &closeRegistry{}
	buildErr := errors.New("build failed")
	require.NoError(t, ConfigureProviders([]Provider{NewProvider("failed",
		func(map[string]any) (Registry, error) { return value, buildErr })}))
	Configure(Spec{Type: "failed"})
	got, err := Get()
	require.ErrorIs(t, err, buildErr)
	require.Nil(t, got)
	require.Equal(t, int32(1), value.closed.Load())
}

func TestGetDiscardsStaleRegistryAndBuildsOnce(t *testing.T) {
	old := &closeRegistry{testRegistry: testRegistry{kind: "old"}}
	next := &closeRegistry{testRegistry: testRegistry{kind: "new"}}
	started, release := make(chan struct{}), make(chan struct{})
	var builds atomic.Int32
	require.NoError(
		t,
		ConfigureProviders(
			[]Provider{NewProvider("generation", func(cfg map[string]any) (Registry, error) {
				_ = CurrentSpec()
				if cfg["version"] == "old" {
					close(started)
					<-release
					return old, nil
				}
				builds.Add(1)
				return next, nil
			})},
		),
	)
	Configure(Spec{Type: "generation", Config: map[string]any{"version": "old"}})
	result := make(chan Registry, 1)
	go func() { r, _ := Get(); result <- r }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("builder did not start")
	}
	Configure(Spec{Type: "generation", Config: map[string]any{"version": "new"}})
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := Get()
			if err != nil || r != next {
				t.Errorf("unexpected registry: %v, %v", r, err)
			}
		}()
	}
	wg.Wait()
	close(release)
	select {
	case got := <-result:
		require.Same(t, next, got)
	case <-time.After(3 * time.Second):
		t.Fatal("stale build did not finish")
	}
	require.Equal(t, int32(1), builds.Load())
	require.Equal(t, int32(1), old.closed.Load())
	require.Zero(t, next.closed.Load())
	require.NoError(t, next.Register(context.Background(), nil))
}

func TestRegistryConfigCopiesAreIsolated(t *testing.T) {
	input := map[string]any{"nested": map[string]any{"items": []string{"original"}}}
	Configure(Spec{Type: "copy", Config: input})
	input["nested"].(map[string]any)["items"].([]string)[0] = "input mutation"
	got := CurrentSpec()
	require.Equal(t, "original", got.Config["nested"].(map[string]any)["items"].([]string)[0])
	got.Config["nested"].(map[string]any)["items"].([]string)[0] = "output mutation"
	require.Equal(
		t,
		"original",
		CurrentSpec().Config["nested"].(map[string]any)["items"].([]string)[0],
	)
	require.NoError(
		t,
		ConfigureProviders(
			[]Provider{NewProvider("copy", func(cfg map[string]any) (Registry, error) {
				cfg["nested"].(map[string]any)["items"].([]string)[0] = "builder mutation"
				return &testRegistry{kind: "copy"}, nil
			})},
		),
	)
	_, err := New("copy", input)
	require.NoError(t, err)
	require.Equal(t, "input mutation", input["nested"].(map[string]any)["items"].([]string)[0])
}
