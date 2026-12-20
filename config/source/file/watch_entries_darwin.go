// Copyright 2026 The codesjoy Authors.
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
	"syscall"
)

// fsnotify's kqueue backend scans for new names on directory writes. Replacing
// a symlink can leave the name and its previous target inode unchanged, so use
// the raw directory write signal to recheck the link without reading the file.
func watchDirectoryEntries(dir string) (<-chan struct{}, func(), error) {
	// #nosec G304 -- The directory comes from the configured local file path.
	file, err := os.Open(dir)
	if err != nil {
		return nil, nil, err
	}
	fd, err := syscall.Kqueue()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	syscall.CloseOnExec(fd)
	var changes [2]syscall.Kevent_t
	syscall.SetKevent(&changes[0], int(file.Fd()), syscall.EVFILT_VNODE,
		syscall.EV_ADD|syscall.EV_CLEAR)
	changes[0].Fflags = syscall.NOTE_WRITE
	syscall.SetKevent(&changes[1], 0, syscall.EVFILT_USER, syscall.EV_ADD|syscall.EV_CLEAR)
	if _, err := syscall.Kevent(fd, changes[:], nil, nil); err != nil {
		_ = syscall.Close(fd)
		_ = file.Close()
		return nil, nil, err
	}

	updates := make(chan struct{}, 1)
	go func() {
		defer close(updates)
		var event [1]syscall.Kevent_t
		for {
			_, err := syscall.Kevent(fd, nil, event[:], nil)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil || event[0].Filter == syscall.EVFILT_USER {
				return
			}
			select {
			case updates <- struct{}{}:
			default:
			}
		}
	}()
	stop := func() {
		var wake [1]syscall.Kevent_t
		syscall.SetKevent(&wake[0], 0, syscall.EVFILT_USER, 0)
		wake[0].Fflags = syscall.NOTE_TRIGGER
		for {
			if _, err := syscall.Kevent(fd, wake[:], nil, nil); !errors.Is(err, syscall.EINTR) {
				break
			}
		}
		for range updates {
		}
		_ = syscall.Close(fd)
		_ = file.Close()
	}
	return updates, stop, nil
}
