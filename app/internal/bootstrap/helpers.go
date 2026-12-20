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

package bootstrap

import (
	"flag"
	"os"
	"strings"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/internal/settings"
)

// Config flag and default path constants.
const (
	ConfigFlagName        = "yggdrasil-config"
	ConfigSourcesEnvName  = "YGGDRASIL_CONFIG_SOURCES"
	ConfigSourcesFlagName = "yggdrasil-config-sources"
	DefaultConfigPath     = "./config.yaml"
)

// ResolveConfigPath returns the config path and whether it was set explicitly.
func ResolveConfigPath(configuredPath string) (string, bool) {
	if path, ok := ParseNamedFlagArg(os.Args[1:], ConfigFlagName); ok {
		return path, true
	}
	if path := strings.TrimSpace(configuredPath); path != "" {
		return path, true
	}
	if path, ok := LookupRegisteredFlagValue(ConfigFlagName); ok {
		return path, false
	}
	return DefaultConfigPath, false
}

// LookupRegisteredFlagValue returns the value of an already registered flag.
func LookupRegisteredFlagValue(name string) (string, bool) {
	f := flag.CommandLine.Lookup(name)
	if f == nil {
		return "", false
	}
	if path := strings.TrimSpace(f.Value.String()); path != "" {
		return path, true
	}
	return "", false
}

// ParseNamedFlagArg extracts one named flag value from raw CLI args.
func ParseNamedFlagArg(args []string, name string) (string, bool) {
	longFlag := "--" + name
	shortFlag := "-" + name
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		switch {
		case arg == longFlag || arg == shortFlag:
			if i+1 < len(args) {
				return strings.TrimSpace(args[i+1]), true
			}
			return "", true
		case strings.HasPrefix(arg, longFlag+"="):
			return strings.TrimSpace(strings.TrimPrefix(arg, longFlag+"=")), true
		case strings.HasPrefix(arg, shortFlag+"="):
			return strings.TrimSpace(strings.TrimPrefix(arg, shortFlag+"=")), true
		}
	}
	return "", false
}

// CompileSnapshot validates and compiles exactly one immutable startup candidate.
func CompileSnapshot(snapshot config.Snapshot) (settings.Resolved, error) {
	if err := settings.ValidateV3RootShape(snapshot.Map()); err != nil {
		return settings.Resolved{}, err
	}
	var root settings.Root
	if err := snapshot.Decode(&root); err != nil {
		return settings.Resolved{}, err
	}
	return settings.Compile(root)
}
