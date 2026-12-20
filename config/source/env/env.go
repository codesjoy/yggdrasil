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

// Package env provides a source for loading configuration from environment variables.
package env

import (
	"os"
	"strconv"
	"strings"

	"github.com/codesjoy/yggdrasil/v3/internal/configtree"

	"github.com/codesjoy/yggdrasil/v3/config/source"
)

type env struct {
	name             string
	prefixes         []string
	strippedPrefixes []string
	ignoredKeys      map[string]struct{}
	parseArray       bool
	arraySep         string
	delimiter        string
}

func (e *env) parseValue(value string) any {
	if intValue, err := strconv.Atoi(value); err == nil {
		return intValue
	}
	if boolValue, err := strconv.ParseBool(value); err == nil {
		return boolValue
	}
	if floatValue, err := strconv.ParseFloat(value, 64); err == nil {
		return floatValue
	}
	return value
}

func (e *env) Read() (source.Data, error) {
	result := make(map[string]any)
	for _, envVar := range os.Environ() {
		rawKey, value, _ := strings.Cut(envVar, "=")
		key := strings.ToLower(rawKey)
		if _, ignored := e.ignoredKeys[key]; ignored {
			continue
		}
		if len(e.prefixes) > 0 || len(e.strippedPrefixes) > 0 {
			notFound := true
			if _, ok := e.matchPrefix(e.prefixes, key); ok {
				notFound = false
			}
			if match, ok := e.matchPrefix(e.strippedPrefixes, key); ok {
				key = strings.TrimPrefix(key, match+e.delimiter)
				notFound = false
			}
			if notFound {
				continue
			}
		}
		var parsed any
		if e.parseArray && strings.Contains(value, e.arraySep) {
			values := strings.Split(value, e.arraySep)
			items := make([]any, len(values))
			for i, item := range values {
				items[i] = e.parseValue(item)
			}
			parsed = items
		} else {
			parsed = e.parseValue(value)
		}
		configtree.MergePath(result, strings.Split(key, e.delimiter), parsed)
	}
	return source.NewMapData(result), nil
}

func (e *env) matchPrefix(pre []string, s string) (string, bool) {
	for _, p := range pre {
		if hasPrefix(s, p, e.delimiter) {
			return p, true
		}
	}
	return "", false
}

func hasPrefix(key, pre, delimiter string) bool {
	if !strings.HasPrefix(key, pre) {
		return false
	}
	if len(key) != len(pre) && !strings.HasPrefix(key[len(pre):], delimiter) {
		return false
	}
	return true
}

func (e *env) Name() string {
	return e.name
}

func (e *env) Kind() string {
	return "env"
}

func (e *env) Close() error {
	return nil
}

// NewSource returns a new env source.
func NewSource(pre, sp []string, opts ...Option) source.Source {
	pre = append([]string(nil), pre...)
	sp = append([]string(nil), sp...)
	for i, item := range pre {
		pre[i] = strings.ToLower(item)
	}
	for i, item := range sp {
		sp[i] = strings.ToLower(item)
	}
	e := &env{
		prefixes:         pre,
		strippedPrefixes: sp,
		ignoredKeys: map[string]struct{}{
			"yggdrasil_config_sources": {},
		},
		delimiter: "_",
		name:      strings.Join(pre, "_"),
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}
