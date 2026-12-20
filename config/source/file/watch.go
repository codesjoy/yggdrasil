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
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/codesjoy/yggdrasil/v3/config/source"
	"github.com/codesjoy/yggdrasil/v3/internal/backoff"
)

const projectionCheckInterval = 2 * time.Second

type fileWatch struct {
	file       *file
	fw         *fsnotify.Watcher
	path       string
	resolved   string
	projection string
	dataTarget string
	entries    <-chan struct{}
	entryDir   string
	stopEntry  func()
}

func (f *file) Watch() (<-chan source.Data, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.enableWatcher {
		return nil, nil
	}
	if f.stopped {
		return nil, errors.New("the file source is stopped")
	}
	if f.watched {
		return nil, errors.New("file watcher is already enabled")
	}
	path, err := filepath.Abs(f.path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &fileWatch{file: f, fw: fw, path: path}
	if err := w.attach(); err != nil {
		_ = fw.Close()
		return nil, err
	}
	f.watched, f.fw = true, fw
	changes := make(chan source.Data, 1)
	go w.run(fw.Events, fw.Errors, changes)
	return changes, nil
}

// attach watches directory entries, not replaceable file inodes. Symlinks also
// watch their current target's parent so in-place writes remain observable.
func (w *fileWatch) attach() error {
	resolved, resolveErr := filepath.EvalSymlinks(w.path)
	if w.projection == "" && resolveErr == nil {
		w.projection = projectionRoot(w.path, resolved)
	}
	desired := map[string]bool{filepath.Dir(w.path): true}
	if w.projection != "" {
		desired = map[string]bool{w.projection: true}
	} else if resolveErr == nil {
		desired[filepath.Dir(resolved)] = true
	}
	for _, dir := range w.fw.WatchList() {
		if desired[dir] {
			delete(desired, dir)
		} else {
			_ = w.fw.Remove(dir)
		}
	}
	for dir := range desired {
		if err := w.fw.Add(dir); err != nil {
			return err
		}
	}
	w.resolved = resolved
	return w.attachEntries()
}

func (w *fileWatch) attachEntries() error {
	dir := w.projection
	if dir == "" {
		dir = filepath.Dir(w.path)
		if w.entryDir == "" {
			if info, err := os.Lstat(w.path); err != nil || info.Mode()&os.ModeSymlink == 0 {
				return nil
			}
		}
	}
	if w.entryDir == dir {
		return nil
	}
	w.closeEntries()
	var err error
	w.entries, w.stopEntry, err = watchDirectoryEntries(dir)
	if err == nil {
		w.entryDir = dir
	}
	return err
}

func (w *fileWatch) closeEntries() {
	if w.stopEntry != nil {
		w.stopEntry()
	}
	w.entries, w.stopEntry, w.entryDir = nil, nil, ""
}

func projectionRoot(path, resolved string) string {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		data := filepath.Join(dir, "..data")
		if _, err := os.Readlink(data); err == nil {
			target, err := filepath.EvalSymlinks(data)
			if err == nil && strings.HasPrefix(resolved, target+string(filepath.Separator)) {
				return dir
			}
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

func (w *fileWatch) relevant(event fsnotify.Event) bool {
	if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename|fsnotify.Remove) == 0 {
		return false
	}
	name := filepath.Clean(event.Name)
	removed := event.Op&(fsnotify.Remove|fsnotify.Rename) != 0
	if w.projection != "" {
		// A version directory or ..data_tmp is not a committed projection.
		return name == filepath.Join(w.projection, "..data") || removed && name == w.projection
	}
	return name == w.path || name == w.resolved || removed &&
		(name == filepath.Dir(w.path) || w.resolved != "" && name == filepath.Dir(w.resolved))
}

func (w *fileWatch) linkChanged() bool {
	if w.projection != "" {
		target, err := os.Readlink(filepath.Join(w.projection, "..data"))
		return err != nil || target != w.dataTarget
	}
	resolved, _ := filepath.EvalSymlinks(w.path)
	return resolved != w.resolved
}

// run owns all mutable watch state and releases the backend even if its streams
// end unexpectedly. Every blocking send and retry can be interrupted by Close.
func (w *fileWatch) run(
	events <-chan fsnotify.Event, watchErrors <-chan error, changes chan<- source.Data,
) {
	defer close(changes)
	defer func() { _ = w.fw.Close() }()
	defer w.closeEntries()
	retry := backoff.Exponential{Config: backoff.Config{
		BaseDelay: 100 * time.Millisecond, Multiplier: 1.6, Jitter: 0.2,
		MaxDelay: 5 * time.Second,
	}}
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var retryC <-chan time.Time
	var poll <-chan time.Time
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	attempt, failed := 0, false
	send := func(data source.Data) bool {
		select {
		case changes <- data:
			return true
		case <-w.file.exit:
			return false
		}
	}
	report := func(err error) bool {
		if !failed {
			failed = true
			return send(watchError{err: err})
		}
		return true
	}
	read := func() bool {
		err := w.attach()
		if w.projection != "" && ticker == nil {
			ticker = time.NewTicker(projectionCheckInterval)
			poll = ticker.C
		}
		target := ""
		if err == nil && w.projection != "" {
			target, err = os.Readlink(filepath.Join(w.projection, "..data"))
		}
		var data source.Data
		if err == nil {
			data, err = w.file.Read()
		}
		if err != nil {
			if !report(err) {
				return false
			}
			timer.Reset(retry.Backoff(attempt))
			retryC = timer.C
			attempt++
			return true
		}
		w.dataTarget = target
		timer.Stop()
		retryC, attempt, failed = nil, 0, false
		return send(data)
	}
	// Reconcile after installing watches to close the initial Read/Watch gap.
	if !read() {
		return
	}
	for {
		select {
		case <-w.file.exit:
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			if w.relevant(event) {
				if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
					if filepath.Clean(event.Name) == w.entryDir {
						w.closeEntries()
					}
					for _, dir := range w.fw.WatchList() {
						if filepath.Clean(event.Name) == dir {
							_ = w.fw.Remove(dir)
						}
					}
				}
				if !read() {
					return
				}
			}
		case err, ok := <-watchErrors:
			if !ok {
				return
			}
			if err != nil {
				failed = true
				if !send(watchError{err: err}) {
					return
				}
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				// An overflow could also hide automatic invalidation of a watch.
				for _, dir := range w.fw.WatchList() {
					_ = w.fw.Remove(dir)
				}
				w.closeEntries()
			}
			// Errors (notably queue overflow) may imply missed events.
			if !read() {
				return
			}
		case <-retryC:
			if !read() {
				return
			}
		case <-poll:
			if w.linkChanged() && !read() {
				return
			}
		case _, ok := <-w.entries:
			if !ok || w.linkChanged() && !read() {
				return
			}
		}
	}
}

// I/O and interpolation errors share the data channel with decode failures.
type watchError struct{ err error }

func (watchError) Bytes() []byte         { return nil }
func (w watchError) Unmarshal(any) error { return w.err }
