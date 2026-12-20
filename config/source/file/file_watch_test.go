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

func TestWatchFiltersRelevantEvents(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config.yaml")
	resolved := filepath.Join(root, "target.yaml")
	w := &fileWatch{path: path, resolved: resolved}
	require.False(t, w.relevant(fsnotify.Event{Name: path, Op: fsnotify.Chmod}))
	require.True(t, w.relevant(fsnotify.Event{Name: path, Op: fsnotify.Write}))
	require.True(t, w.relevant(fsnotify.Event{Name: resolved, Op: fsnotify.Write}))
	require.False(
		t,
		w.relevant(fsnotify.Event{Name: filepath.Join(root, "other"), Op: fsnotify.Write}),
	)

	w.projection = root
	require.True(t, w.relevant(fsnotify.Event{
		Name: filepath.Join(root, "..data"), Op: fsnotify.Rename,
	}))
	require.False(t, w.relevant(fsnotify.Event{
		Name: filepath.Join(root, "..data_tmp"), Op: fsnotify.Create,
	}))
	require.False(t, w.relevant(fsnotify.Event{
		Name: filepath.Join(root, "..2026_01"), Op: fsnotify.Create,
	}))
}

func TestAttachWatchesParentDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("app:\n  name: demo\n"), 0o600))

	fw, err := fsnotify.NewWatcher()
	require.NoError(t, err)
	defer fw.Close()
	w := &fileWatch{file: &file{path: path}, fw: fw, path: path}
	require.NoError(t, w.attach())
	require.Contains(t, fw.WatchList(), dir)
	require.NotContains(t, fw.WatchList(), path)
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

	src := NewSource(path, true).(*file)
	changes, err := src.Watch()
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	require.NoError(t, src.Close())
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-changes:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("close did not interrupt replacement wait")
		}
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

func TestWatchFollowsSymbolicLinkReplacement(t *testing.T) {
	first := filepath.Join(t.TempDir(), "target.yaml")
	second := filepath.Join(t.TempDir(), "target.yaml")
	require.NoError(t, os.WriteFile(first, []byte("value: first"), 0o600))
	require.NoError(t, os.WriteFile(second, []byte("value: second"), 0o600))
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.Symlink(first, path))
	src := NewSource(path, true).(*file)
	changes, err := src.Watch()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, src.Close()) })
	waitForValue := func(want string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case data, ok := <-changes:
				require.True(t, ok, "watch ended unexpectedly")
				var values map[string]any
				if data.Unmarshal(&values) == nil && values["value"] == want {
					return
				}
			case <-deadline:
				t.Fatalf("missing symlink update %q", want)
			}
		}
	}
	waitForValue("first")
	require.NoError(t, os.WriteFile(first, []byte("value: first-write"), 0o600))
	waitForValue("first-write")
	require.NoError(t, os.Symlink(second, path+".new"))
	require.NoError(t, os.Rename(path+".new", path))
	waitForValue("second")
	require.NoError(t, os.WriteFile(second, []byte("value: second-write"), 0o600))
	waitForValue("second-write")
}

func TestWatchReportsReadErrorAndRecoversAfterDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("value: original"), 0o600))
	src := NewSource(path, true).(*file)
	defer src.Close()
	changes, err := src.Watch()
	require.NoError(t, err)
	var initial map[string]any
	require.NoError(t, nextWatchData(t, changes).Unmarshal(&initial))
	require.NoError(t, os.Remove(path))
	select {
	case data := <-changes:
		var out map[string]any
		require.NotNil(t, data)
		require.ErrorIs(t, data.Unmarshal(&out), os.ErrNotExist)
	case <-time.After(3 * time.Second):
		t.Fatal("no file removal diagnostic")
	}
	require.NoError(t, os.WriteFile(path, []byte("value: original"), 0o600))
	select {
	case data := <-changes:
		var out map[string]any
		require.NoError(t, data.Unmarshal(&out))
		require.Equal(t, initial, out)
	case <-time.After(3 * time.Second):
		t.Fatal("no update after recreation")
	}
}

func nextWatchData(t *testing.T, changes <-chan source.Data) source.Data {
	t.Helper()
	select {
	case data, ok := <-changes:
		require.True(t, ok, "watch ended unexpectedly")
		return data
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a file watch event")
		return nil
	}
}

func TestWatchKubernetesProjectionDataSymlinkRotation(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "..2026_01")
	second := filepath.Join(root, "..2026_02")
	require.NoError(t, os.MkdirAll(filepath.Join(first, "nested"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(second, "nested"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(first, "config.yaml"),
		[]byte("value: first\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(second, "config.yaml"),
		[]byte("value: second\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(first, "nested", "config.yaml"),
		[]byte("value: first-nested\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(second, "nested", "config.yaml"),
		[]byte("value: second-nested\n"), 0o600))
	require.NoError(t, os.Symlink("..2026_01", filepath.Join(root, "..data")))
	require.NoError(t, os.Symlink(filepath.Join("..data", "config.yaml"),
		filepath.Join(root, "config.yaml")))
	require.NoError(t, os.Mkdir(filepath.Join(root, "nested"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join("..", "..data", "nested", "config.yaml"),
		filepath.Join(root, "nested", "config.yaml")))

	verifyRotation := func(configPath, want string) {
		reset := filepath.Join(root, "..data_reset")
		require.NoError(t, os.Symlink("..2026_01", reset))
		require.NoError(t, os.Rename(reset, filepath.Join(root, "..data")))
		src := NewSource(configPath, true).(*file)
		changes, err := src.Watch()
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, src.Close()) })
		deadline := time.After(3 * time.Second)
		select {
		case initial := <-changes:
			var got map[string]any
			require.NoError(t, initial.Unmarshal(&got))
			require.NotEmpty(t, got)
		case <-deadline:
			t.Fatal("missing initial projection snapshot")
		}
		tempLink := filepath.Join(root, "..data_tmp")
		require.NoError(t, os.Symlink("..2026_02", tempLink))
		require.NoError(t, os.Rename(tempLink, filepath.Join(root, "..data")))
		for {
			select {
			case data, ok := <-changes:
				if !ok {
					t.Fatal("watch closed during projection rotation")
				}
				var got map[string]any
				if err := data.Unmarshal(&got); err != nil {
					continue
				}
				if got["value"] == want {
					return
				}
			case <-deadline:
				t.Fatalf("projection did not expose %q", want)
			}
		}
	}
	verifyRotation(filepath.Join(root, "config.yaml"), "second")
	verifyRotation(filepath.Join(root, "nested", "config.yaml"), "second-nested")
}

func TestWatchResyncsAfterMissedProjectionEvent(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "..2026_01")
	second := filepath.Join(root, "..2026_02")
	require.NoError(t, os.Mkdir(first, 0o700))
	require.NoError(t, os.Mkdir(second, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(first, "config.yaml"),
		[]byte("value: first\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(second, "config.yaml"),
		[]byte("value: second\n"), 0o600))
	require.NoError(t, os.Symlink("..2026_01", filepath.Join(root, "..data")))
	path := filepath.Join(root, "config.yaml")
	require.NoError(t, os.Symlink(filepath.Join("..data", "config.yaml"), path))

	fw, err := fsnotify.NewWatcher()
	require.NoError(t, err)
	src := &file{path: path, parser: yaml.Unmarshal, exit: make(chan bool)}
	// Simulate dropping both the fsnotify and native directory signals.
	w := &fileWatch{file: src, fw: fw, path: path, entryDir: root}
	events := make(chan fsnotify.Event)
	watchErrors := make(chan error)
	changes := make(chan source.Data, 2)
	done := make(chan struct{})
	go func() {
		w.run(events, watchErrors, changes)
		close(done)
	}()
	t.Cleanup(func() {
		close(src.exit)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("file watcher did not stop")
		}
	})
	initial := nextWatchData(t, changes)
	var values map[string]any
	require.NoError(t, initial.Unmarshal(&values))
	tempLink := filepath.Join(root, "..data_tmp")
	require.NoError(t, os.Symlink("..2026_02", tempLink))
	require.NoError(t, os.Rename(tempLink, filepath.Join(root, "..data")))

	select {
	case data := <-changes:
		require.NoError(t, data.Unmarshal(&values))
		require.Equal(t, "second", values["value"])
	case <-time.After(3 * time.Second):
		t.Fatal("polling did not recover the missed projection event")
	}
}

func TestWatchOverflowResyncsFileContents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("value: first\n"), 0o600))
	fw, err := fsnotify.NewWatcher()
	require.NoError(t, err)
	src := &file{path: path, parser: yaml.Unmarshal, exit: make(chan bool)}
	w := &fileWatch{file: src, fw: fw, path: path}
	events := make(chan fsnotify.Event)
	watchErrors := make(chan error, 1)
	changes := make(chan source.Data, 3)
	done := make(chan struct{})
	go func() {
		w.run(events, watchErrors, changes)
		close(done)
	}()
	t.Cleanup(func() {
		close(src.exit)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("file watcher did not stop")
		}
	})
	nextWatchData(t, changes)
	require.NoError(t, os.WriteFile(path, []byte("value: second\n"), 0o600))
	watchErrors <- fsnotify.ErrEventOverflow
	var out map[string]any
	require.ErrorIs(t, nextWatchData(t, changes).Unmarshal(&out), fsnotify.ErrEventOverflow)
	require.NoError(t, nextWatchData(t, changes).Unmarshal(&out))
	require.Equal(t, "second", out["value"])
	close(events)
	select {
	case _, ok := <-changes:
		require.False(t, ok, "event stream ended without closing the source stream")
		require.ErrorIs(t, fw.Add(filepath.Dir(path)), fsnotify.ErrClosed)
	case <-time.After(2 * time.Second):
		t.Fatal("source stream outlived the backend")
	}
}
