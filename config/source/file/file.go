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

// Package file provides functionality for reading configuration from a file.
package file

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/codesjoy/pkg/utils/xgo"
	"github.com/fsnotify/fsnotify"
	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"github.com/codesjoy/yggdrasil/v3/config/source"
	"github.com/codesjoy/yggdrasil/v3/internal/backoff"
)

var errSourceClosed = errors.New("the file source is closed")

type file struct {
	mu            sync.Mutex
	exit          chan bool
	path          string
	parser        source.Parser
	enableWatcher bool

	stopped bool
	watched bool
	fw      *fsnotify.Watcher
}

func (f *file) Read() (source.Data, error) {
	fh, err := os.Open(f.path)
	if err != nil {
		return nil, err
	}
	defer fh.Close() //nolint:errcheck
	b, err := io.ReadAll(fh)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(b, []byte("${")) && isStructuredTextParser(f.parser) {
		var parsed map[string]any
		if err := f.parser(b, &parsed); err != nil {
			return nil, err
		}
		parsed, err = expandStringValues(fmt.Sprintf("file %q", f.path), parsed)
		if err != nil {
			return nil, err
		}
		return source.NewMapData(parsed), nil
	}
	b, err = source.ExpandEnvPlaceholders(fmt.Sprintf("file %q", f.path), b)
	if err != nil {
		return nil, err
	}
	return source.NewBytesData(b, f.parser), nil
}

func isStructuredTextParser(parser source.Parser) bool {
	if parser == nil {
		return false
	}

	ptr := reflect.ValueOf(parser).Pointer()
	return ptr == reflect.ValueOf(json.Unmarshal).Pointer() ||
		ptr == reflect.ValueOf(yaml.Unmarshal).Pointer() ||
		ptr == reflect.ValueOf(toml.Unmarshal).Pointer()
}

func expandStringValues(scope string, value map[string]any) (map[string]any, error) {
	expanded, err := source.ExpandEnvPlaceholdersInValue(scope, value)
	if err != nil {
		return nil, err
	}

	result, ok := expanded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expanded %s is not a map", scope)
	}
	return result, nil
}

func (f *file) Name() string {
	return f.path
}

func (f *file) Kind() string {
	return "file"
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
	f.watched = true
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		f.watched = false
		return nil, err
	}
	if err = fw.Add(f.path); err != nil {
		_ = fw.Close()
		f.watched = false
		return nil, err
	}
	f.fw = fw
	change := make(chan source.Data, 1)
	xgo.Go(func() {
		defer close(change)
		for {
			chg, err := f.watch()
			if err != nil {
				if errors.Is(err, errSourceClosed) {
					return
				}
				slog.Error("fault to watch file", slog.Any("error", err))
				continue
			}
			if chg == nil {
				return
			}
			select {
			case change <- chg:
			case <-f.exit:
				return
			}
		}
	})
	return change, nil
}

func (f *file) watch() (source.Data, error) {
	f.mu.Lock()
	if f.stopped {
		f.mu.Unlock()
		return nil, errSourceClosed
	}
	fw := f.fw
	f.mu.Unlock()
	if fw == nil {
		return nil, errSourceClosed
	}
	select {
	case <-f.exit:
		return nil, errSourceClosed
	default:
	}
	for {
		select {
		case event, ok := <-fw.Events:
			if !ok {
				return nil, errSourceClosed
			}
			if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename|fsnotify.Remove) == 0 {
				continue
			}
			if event.Op&(fsnotify.Rename|fsnotify.Remove) != 0 {
				func() {
					bo := backoff.Exponential{Config: backoff.Config{
						BaseDelay:  time.Second,
						Multiplier: 1.6,
						Jitter:     0.2,
						MaxDelay:   time.Second * 30,
					}}
					retries := 0
					t := time.NewTimer(time.Millisecond)
					defer t.Stop()
					for {
						select {
						case <-f.exit:
							return
						case <-t.C:
							_, err := os.Stat(f.path)
							if err == nil || !errors.Is(err, os.ErrNotExist) {
								if err = fw.Add(f.path); err == nil {
									return
								}
							}
							slog.Error("add watch", slog.Any("error", err))
							retries++
							t.Reset(bo.Backoff(retries))
						}
					}
				}()
			}
			_, err := os.Stat(f.path)
			if err != nil {
				return nil, err
			}
			return f.Read()
		case err, ok := <-fw.Errors:
			if !ok {
				return nil, errSourceClosed
			}
			return nil, err
		case <-f.exit:
			return nil, errSourceClosed
		}
	}
}

func (f *file) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped {
		return nil
	}
	f.stopped = true
	close(f.exit)
	if f.fw != nil {
		err := f.fw.Close()
		f.fw = nil
		return err
	}
	return nil
}

// NewSource returns a new file source.
func NewSource(path string, watchable bool, parser ...source.Parser) source.Source {
	var p source.Parser
	if len(parser) > 0 {
		p = parser[0]
	} else {
		p, _ = source.ParseParser(strings.Trim(filepath.Ext(path), "."))
		if p == nil {
			p = yaml.Unmarshal
		}
	}
	return &file{
		path:          path,
		enableWatcher: watchable,
		parser:        p,
		exit:          make(chan bool),
	}
}
