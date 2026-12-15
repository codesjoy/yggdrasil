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

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"sync"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/observability/logger"
	"go.opentelemetry.io/contrib/bridges/otelslog"
)

type loggingResources struct {
	mu      sync.Mutex
	closers []io.Closer
	levels  []*slog.LevelVar
	remote  slog.LevelVar
	once    sync.Once
	err     error
}

func (r *loggingResources) close(context.Context) error {
	r.once.Do(func() {
		for _, closer := range r.closers {
			r.err = errors.Join(r.err, closer.Close())
		}
	})
	return r.err
}

func (r *loggingResources) track(
	builders map[string]logger.WriterBuilder,
) map[string]logger.WriterBuilder {
	out := maps.Clone(builders)
	for name, builder := range builders {
		out[name] = func(name string) (io.Writer, error) {
			writer, err := builder(name)
			if err == nil {
				if closer, ok := writer.(io.Closer); ok && writer != os.Stdout &&
					writer != os.Stderr {
					r.mu.Lock()
					r.closers = append(r.closers, closer)
					r.mu.Unlock()
				}
			}

			return writer, err
		}
	}
	return out
}

func loggingLevels(cfg logger.Settings) ([]slog.Level, slog.Level, error) {
	values := []string{cfg.Level}
	if cfg.Outputs != nil {
		values = nil
		for _, output := range cfg.Outputs {
			level := output.Level
			if level == "" {
				level = cfg.Level
			}
			values = append(values, level)
		}
	}
	levels := make([]slog.Level, len(values))
	for i, value := range values {
		if value == "" {
			value = "info"
		}
		if err := levels[i].UnmarshalText([]byte(value)); err != nil {
			return nil, 0, err
		}
	}
	if cfg.Outputs == nil {
		payload := cfg.Handlers["default"].Config
		if _, exists := payload["level"]; exists {
			var legacy struct {
				Level slog.Level `mapstructure:"level"`
			}
			if err := config.NewSnapshot(payload).Decode(&legacy); err != nil {
				return nil, 0, err
			}
			levels[0] = legacy.Level
		}
	}
	var remote slog.Level
	value := cfg.RemoteLevel
	if value == "" {
		value = "error"
	}
	err := remote.UnmarshalText([]byte(value))
	return levels, remote, err
}

func (s *Snapshot) buildLoggingHandler() (slog.Handler, error) {
	if s.logging == nil {
		s.logging = &loggingResources{}
	}
	levels, remote, err := loggingLevels(s.Resolved.Logging)
	if err != nil {
		return nil, err
	}
	s.logging.remote.Set(remote)
	handlers := make([]slog.Handler, 0, len(levels))
	for i, level := range levels {
		lv := &slog.LevelVar{}
		lv.Set(level)
		s.logging.levels = append(s.logging.levels, lv)
		name := "default"
		var output logger.OutputSpec
		if s.Resolved.Logging.Outputs != nil {
			name = fmt.Sprintf("output-%d", i)
			output = s.Resolved.Logging.Outputs[i]
		}
		var handler slog.Handler
		if output.Type == "otel" {
			if s.LoggerProvider == nil {
				return nil, fmt.Errorf("logger provider %q is unavailable", output.Provider)
			}
			handler = &otelLevelHandler{
				level: lv,
				base: otelslog.NewHandler(
					"github.com/codesjoy/yggdrasil/v3",
					otelslog.WithLoggerProvider(s.LoggerProvider),
					otelslog.WithSource(output.AddSource),
				),
			}
		} else {
			spec := s.Resolved.Logging.Handlers[name]
			typeName := spec.Type
			if typeName == "console" {
				typeName = "text"
			}
			if typeName == "" {
				typeName = "text"
			}
			builder := s.LoggerHandlerBuilders[typeName]
			if builder == nil {
				return nil, fmt.Errorf("handler builder for type %s not found", spec.Type)
			}
			cfg := maps.Clone(spec.Config)
			if cfg == nil {
				cfg = map[string]any{}
			}
			cfg["runtime_level"] = lv
			writerName := spec.Writer
			if writerName == "" {
				writerName = "default"
			}
			handler, err = builder(writerName, cfg)
			if err != nil {
				return nil, err
			}
		}
		handlers = append(handlers, handler)
	}
	if len(handlers) == 1 {
		return handlers[0], nil
	}
	return slog.NewMultiHandler(handlers...), nil
}

type otelLevelHandler struct {
	level *slog.LevelVar
	base  slog.Handler
}

func (h *otelLevelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.level.Level() && h.base.Enabled(ctx, level)
}

func (h *otelLevelHandler) Handle(ctx context.Context, record slog.Record) error {
	return h.base.Handle(ctx, record)
}

func (h *otelLevelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &otelLevelHandler{level: h.level, base: h.base.WithAttrs(attrs)}
}

func (h *otelLevelHandler) WithGroup(name string) slog.Handler {
	return &otelLevelHandler{level: h.level, base: h.base.WithGroup(name)}
}

func setLoggingLevels(resources *loggingResources, levels []slog.Level, remote slog.Level) {
	if resources == nil {
		return
	}
	for i, level := range levels {
		if i < len(resources.levels) {
			resources.levels[i].Set(level)
		}
	}
	resources.remote.Set(remote)
}
