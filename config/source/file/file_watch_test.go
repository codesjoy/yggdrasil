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

package file

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/codesjoy/yggdrasil/v3/config/source"
)

func TestWatchGuardBranches(t *testing.T) {
	src := NewSource("/tmp/a.yaml", false).(*file)
	change, err := src.Watch()
	require.NoError(t, err)
	require.Nil(t, change)

	stopped := &file{enableWatcher: true, stopped: true, exit: make(chan bool)}
	_, err = stopped.Watch()
	require.Error(t, err)
	require.Contains(t, err.Error(), "stopped")

	watched := &file{enableWatcher: true, watched: true, exit: make(chan bool)}
	_, err = watched.Watch()
	require.Error(t, err)
	require.Contains(t, err.Error(), "already enabled")

	missing := NewSource(filepath.Join(t.TempDir(), "missing.yaml"), true).(*file)
	_, err = missing.Watch()
	require.Error(t, err)
}

func TestWatchMethodErrorExitAndEvent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("app:\n  name: demo\n"), 0o600))

	f := &file{
		path:   path,
		parser: yaml.Unmarshal,
		exit:   make(chan bool),
		fw: &fsnotify.Watcher{
			Events: make(chan fsnotify.Event, 1),
			Errors: make(chan error, 1),
		},
	}

	f.fw.Events <- fsnotify.Event{Name: path, Op: fsnotify.Write}
	data, err := f.watch(nil)
	require.NoError(t, err)
	require.NotNil(t, data)

	watchErr := errors.New("watch error")
	f.fw.Errors <- watchErr
	_, err = f.watch(nil)
	require.ErrorIs(t, err, watchErr)

	close(f.exit)
	_, err = f.watch(nil)
	require.ErrorIs(t, err, errSourceClosed)
}

func TestWatchMethodExitWhileWaiting(t *testing.T) {
	f := &file{
		path:   filepath.Join(t.TempDir(), "config.yaml"),
		parser: yaml.Unmarshal,
		exit:   make(chan bool),
		fw: &fsnotify.Watcher{
			Events: make(chan fsnotify.Event),
			Errors: make(chan error),
		},
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		close(f.exit)
	}()

	_, err := f.watch(nil)
	require.ErrorIs(t, err, errSourceClosed)
}

func TestReattachExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("app:\n  name: demo\n"), 0o600))

	fw, err := fsnotify.NewWatcher()
	require.NoError(t, err)
	defer fw.Close()
	// Exercise reattachment without writing to the backend-owned event channel.
	f := &file{path: path, exit: make(chan bool)}
	require.NoError(t, f.reattach(fw, nil))
	require.Contains(t, fw.WatchList(), path)
}

func TestWatchMethodEventPathMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	f := &file{
		path:   path,
		parser: yaml.Unmarshal,
		exit:   make(chan bool),
		fw: &fsnotify.Watcher{
			Events: make(chan fsnotify.Event, 1),
			Errors: make(chan error, 1),
		},
	}

	f.fw.Events <- fsnotify.Event{Name: path, Op: fsnotify.Write}
	_, err := f.watch(nil)
	require.Error(t, err)
	require.True(t, errors.Is(err, os.ErrNotExist))
}

func TestWatchSuccessAndCloseIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("app:\n  name: demo\n"), 0o600))

	src := NewSource(path, true).(*file)
	changeCh, err := src.Watch()
	require.NoError(t, err)
	require.NotNil(t, changeCh)

	require.NoError(t, os.WriteFile(path, []byte("app:\n  name: changed\n"), 0o600))

	var data source.Data
	select {
	case data = <-changeCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting file watch change")
	}
	require.NotNil(t, data)

	var out map[string]any
	require.NoError(t, data.Unmarshal(&out))
	require.Equal(t, "changed", out["app"].(map[string]any)["name"])

	require.NoError(t, src.Close())
	require.NoError(t, src.Close())
}

func TestWatchIgnoresChmodAndClosesDuringReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("value: original"), 0o600))
	f := &file{
		path:   path,
		parser: yaml.Unmarshal,
		exit:   make(chan bool),
		fw:     &fsnotify.Watcher{Events: make(chan fsnotify.Event, 2), Errors: make(chan error)},
	}
	f.fw.Events <- fsnotify.Event{Name: path, Op: fsnotify.Chmod}
	f.fw.Events <- fsnotify.Event{Name: path, Op: fsnotify.Write}
	data, err := f.watch(nil)
	require.NoError(t, err)
	require.NotNil(t, data)
	require.Empty(t, f.fw.Events)

	src := NewSource(path, true).(*file)
	changes, err := src.Watch()
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	require.NoError(t, src.Close())
	select {
	case _, ok := <-changes:
		require.False(t, ok)
	case <-time.After(3 * time.Second):
		t.Fatal("close did not interrupt replacement wait")
	}
}

func TestWatchReattachesAfterAtomicReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("value: original"), 0o600))
	src := NewSource(path, true).(*file)
	changes, err := src.Watch()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, src.Close()) })
	replacement := filepath.Join(dir, "replacement.yaml")
	require.NoError(t, os.WriteFile(replacement, []byte("value: replacement"), 0o600))
	require.NoError(t, os.Rename(replacement, path))
	waitFor := func(want string) {
		deadline := time.After(3 * time.Second)
		for {
			select {
			case data := <-changes:
				require.NotNil(t, data)
				var values map[string]any
				require.NoError(t, data.Unmarshal(&values))
				if values["value"] == want {
					return
				}
			case <-deadline:
				t.Fatalf("no update for %s", want)
			}
		}
	}
	waitFor("replacement")
	require.NoError(t, os.WriteFile(path, []byte("value: after"), 0o600))
	waitFor("after")
}

func TestWatchReportsReadErrorAndRecoversAfterDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("value: original"), 0o600))
	src := NewSource(path, true).(*file)
	defer src.Close()
	changes, err := src.Watch()
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	select {
	case data := <-changes:
		var out map[string]any
		require.NotNil(t, data)
		require.ErrorIs(t, data.Unmarshal(&out), os.ErrNotExist)
	case <-time.After(3 * time.Second):
		t.Fatal("no file removal diagnostic")
	}
	require.NoError(t, os.WriteFile(path, []byte("value: restored"), 0o600))
	select {
	case data := <-changes:
		var out map[string]any
		require.NoError(t, data.Unmarshal(&out))
		require.Equal(t, "restored", out["value"])
	case <-time.After(3 * time.Second):
		t.Fatal("no update after recreation")
	}
}
