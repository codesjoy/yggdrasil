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

package stats

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHandlerGenerationSurvivesReconfiguration(t *testing.T) {
	old, next := &mockHandler{}, &mockHandler{}
	started, release := make(chan struct{}), make(chan struct{})
	var oldCalls, nextCalls atomic.Int32
	ConfigureHandlerBuilders(map[string]HandlerBuilder{
		"old": func(bool) Handler { oldCalls.Add(1); close(started); <-release; return old },
		"new": func(bool) Handler { nextCalls.Add(1); _ = CurrentSettings(); return next },
	})
	Configure(Settings{Server: "old"})
	result := make(chan Handler, 1)
	go func() { result <- GetServerHandler() }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("builder did not start")
	}
	Configure(Settings{Server: "new"})
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if GetServerHandler() != next {
				t.Error("unexpected new handler")
			}
		}()
	}
	wg.Wait()
	close(release)
	select {
	case got := <-result:
		require.Same(t, old, got)
	case <-time.After(3 * time.Second):
		t.Fatal("old generation did not finish")
	}
	require.Same(t, next, GetServerHandler())
	require.Equal(t, int32(1), oldCalls.Load())
	require.Equal(t, int32(1), nextCalls.Load())
}

func TestHandlerBuilderCanReconfigureWithoutGlobalLock(t *testing.T) {
	Configure(Settings{Server: "reentrant"})
	ConfigureHandlerBuilders(map[string]HandlerBuilder{"reentrant": func(bool) Handler {
		_ = GetHandlerBuilder("reentrant")
		Configure(Settings{})
		return NoOpHandler
	}})
	done := make(chan Handler, 1)
	go func() { done <- GetServerHandler() }()
	select {
	case got := <-done:
		require.Same(t, NoOpHandler, got)
	case <-time.After(3 * time.Second):
		t.Fatal("builder deadlocked while reconfiguring")
	}
	require.Same(t, NoOpHandler, GetServerHandler())
}
