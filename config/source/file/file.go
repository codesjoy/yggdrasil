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
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"github.com/fsnotify/fsnotify"
	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"github.com/codesjoy/yggdrasil/v3/config/source"
)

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
	if f.parser == nil {
		return nil, errors.New("config file parser is nil")
	}
	b, err := os.ReadFile(f.path)
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(b, []byte("${")) {
		return source.NewBytesData(b, f.parser), nil
	}
	if isStructuredTextParser(f.parser) {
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
