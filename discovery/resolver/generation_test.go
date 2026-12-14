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

package resolver

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type closeResolver struct {
	testResolver
	closed atomic.Int32
}

func (r *closeResolver) Close() error { r.closed.Add(1); return nil }

func TestFailedResolverBuildClosesUnpublishedValue(t *testing.T) {
	value := &closeResolver{}
	buildErr := errors.New("build failed")
	require.NoError(t, ConfigureProviders([]Provider{NewProvider("failed",
		func(string) (Resolver, error) { return value, buildErr })}))
	Configure(map[string]Spec{"svc": {Type: "failed"}})
	got, err := Get("svc")
	require.ErrorIs(t, err, buildErr)
	require.Nil(t, got)
	require.Equal(t, int32(1), value.closed.Load())
}

func TestGetDiscardsStaleResolverAndBuildsOnce(t *testing.T) {
	old := &closeResolver{testResolver: testResolver{kind: "old"}}
	next := &closeResolver{testResolver: testResolver{kind: "new"}}
	started, release := make(chan struct{}), make(chan struct{})
	var builds atomic.Int32
	require.NoError(
		t,
		ConfigureProviders(
			[]Provider{NewProvider("generation", func(name string) (Resolver, error) {
				if CurrentSpec(name).Config["version"] == "old" {
					close(started)
					<-release
					return old, nil
				}
				builds.Add(1)
				return next, nil
			})},
		),
	)
	Configure(
		map[string]Spec{"svc": {Type: "generation", Config: map[string]any{"version": "old"}}},
	)
	result := make(chan Resolver, 1)
	go func() { r, _ := Get("svc"); result <- r }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("builder did not start")
	}
	Configure(
		map[string]Spec{"svc": {Type: "generation", Config: map[string]any{"version": "new"}}},
	)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := Get("svc")
			if err != nil || r != next {
				t.Errorf("unexpected resolver: %v, %v", r, err)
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
}

func TestResolverSpecsAreIsolated(t *testing.T) {
	input := map[string]Spec{
		"svc": {Type: "copy", Config: map[string]any{"items": []string{"original"}}},
	}
	Configure(input)
	input["svc"].Config["items"].([]string)[0] = "input mutation"
	output := CurrentSpec("svc")
	require.Equal(t, "original", output.Config["items"].([]string)[0])
	output.Config["items"].([]string)[0] = "output mutation"
	require.Equal(t, "original", CurrentSpec("svc").Config["items"].([]string)[0])
}
