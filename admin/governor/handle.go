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

package governor

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"unicode"

	"github.com/codesjoy/yggdrasil/v3/config"
	"github.com/codesjoy/yggdrasil/v3/config/source/memory"
	"github.com/codesjoy/yggdrasil/v3/internal/configtree"
)

// HandleFunc registers a new route with this governor instance.
func (s *Server) HandleFunc(pattern string, handler http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.routes, pattern) {
		return
	}
	s.mux.HandleFunc(pattern, handler)
	s.routes = append(s.routes, pattern)
}

// Handle registers a method-scoped route with this governor instance.
// An empty method matches every HTTP method.
func (s *Server) Handle(method, pattern string, handler http.HandlerFunc) {
	if handler == nil {
		return
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	s.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if method != "" && !strings.EqualFold(r.Method, method) {
			w.Header().Set("Allow", method)
			respErr(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
			return
		}
		handler(w, r)
	})
}

// HasRoute reports whether a route pattern is already registered.
func (s *Server) HasRoute(pattern string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.routes, pattern)
}

// ErrResponse represents an error response.
type ErrResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

type setConfigReq struct {
	Paths [][]string `json:"paths"`
	Data  []any      `json:"data"`
}

func (s *Server) installDefaultRoutes() {
	s.HandleFunc("/", s.routesHandle)
	s.HandleFunc("/routes", s.routesHandle)
	if s.cfg.ExposePprof {
		s.installPprofRoutes()
	}
	if s.cfg.ExposeEnv {
		s.HandleFunc("/env", s.envHandle)
	}
	s.HandleFunc("/configs", s.configHandle)
	if info, ok := debug.ReadBuildInfo(); ok {
		s.HandleFunc("/build_info", s.newBuildInfoHandle(info))
	}
}

func (s *Server) routesHandle(resp http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/routes" {
		http.NotFound(resp, r)
		return
	}
	s.mu.Lock()
	routes := append([]string(nil), s.routes...)
	s.mu.Unlock()
	resp.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(resp).Encode(routes)
}

func respErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	data, _ := json.Marshal(&ErrResponse{
		Code: code,
		Msg:  err.Error(),
	})
	_, _ = w.Write(data)
}

func respSuccess(w http.ResponseWriter, r *http.Request, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	encoder := json.NewEncoder(w)
	if r.URL.Query().Get("pretty") == "true" {
		encoder.SetIndent("", "    ")
	}
	w.WriteHeader(http.StatusOK)
	if data != nil {
		_ = encoder.Encode(data)
	}
}

func respNoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setConfig(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.AllowConfigPatch {
		respErr(w, http.StatusForbidden, errors.New("governor config patch is disabled"))
		return
	}
	cfg := &setConfigReq{}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(cfg); err != nil {
		respErr(w, http.StatusBadRequest, err)
		return
	}
	if err := validateConfigPatchRequest(cfg.Paths, cfg.Data); err != nil {
		respErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.applyConfigPatch(cfg.Paths, cfg.Data); err != nil {
		respErr(w, http.StatusBadRequest, err)
		return
	}
	respNoContent(w)
}

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	if s.manager == nil {
		respSuccess(w, r, json.RawMessage([]byte("{}")))
		return
	}
	redacted, err := redactSnapshot(s.manager.Snapshot().Value(), s.cfg.RedactPaths)
	if err != nil {
		respErr(w, http.StatusInternalServerError, errors.New("encode redacted configuration"))
		return
	}
	respSuccess(w, r, redacted)
}

func (s *Server) configHandle(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.getConfig(w, r)
	case http.MethodPut, http.MethodPost:
		s.setConfig(w, r)
	default:
		w.Header().Set("Allow", "GET, POST, PUT")
		respErr(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
	}
}

func (s *Server) envHandle(w http.ResponseWriter, r *http.Request) {
	respSuccess(w, r, os.Environ())
}

func (s *Server) newBuildInfoHandle(info *debug.BuildInfo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		respSuccess(w, r, info)
	}
}

func (s *Server) applyConfigPatch(paths [][]string, values []any) error {
	s.configPatchMu.Lock()
	defer s.configPatchMu.Unlock()
	if s.manager == nil {
		return errors.New("config manager is not configured")
	}
	candidate := configtree.NormalizeMap(s.configPatchData)
	for i := range paths {
		setNestedValue(candidate, paths[i], values[i])
	}
	if err := s.manager.LoadLayer(
		"governor.config_patch",
		config.PriorityOverride,
		memory.NewSource("governor.config_patch", candidate),
	); err != nil {
		return err
	}
	s.configPatchData = candidate
	return nil
}

func validateConfigPatchRequest(paths [][]string, values []any) error {
	if len(paths) != len(values) {
		return errors.New("the quantity of path and value does not match")
	}
	if len(paths) == 0 {
		return errors.New("paths is required")
	}
	for i := range paths {
		if len(paths[i]) == 0 {
			return fmt.Errorf("paths[%d] is empty", i)
		}
		for j := range paths[i] {
			paths[i][j] = strings.TrimSpace(paths[i][j])
			if paths[i][j] == "" {
				return fmt.Errorf("paths[%d][%d] is empty", i, j)
			}
		}
	}
	return nil
}

func setNestedValue(dst map[string]any, path []string, val any) {
	if len(path) == 0 {
		return
	}
	config.SetPath(dst, val, path...)
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	if !s.cfg.Auth.Enabled() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.authorize(r) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.TrimSpace(s.cfg.Auth.Token) != "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
		} else {
			w.Header().Set("WWW-Authenticate", `Basic realm="governor"`)
		}
		respErr(w, http.StatusUnauthorized, errors.New("unauthorized"))
	})
}

func (s *Server) authorize(r *http.Request) bool {
	if token := strings.TrimSpace(s.cfg.Auth.Token); token != "" {
		header := strings.TrimSpace(r.Header.Get("Authorization"))
		if !strings.HasPrefix(strings.ToLower(header), "bearer ") {
			return false
		}
		received := strings.TrimSpace(header[len("Bearer "):])
		return secureEqual(received, token)
	}
	username := strings.TrimSpace(s.cfg.Auth.Basic.Username)
	password := strings.TrimSpace(s.cfg.Auth.Basic.Password)
	if username == "" && password == "" {
		return true
	}
	u, p, ok := r.BasicAuth()
	if !ok {
		return false
	}
	return secureEqual(strings.TrimSpace(u), username) &&
		secureEqual(strings.TrimSpace(p), password)
}

func secureEqual(a, b string) bool {
	aHash, bHash := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(aHash[:], bHash[:]) == 1
}

const redactedValue = "[REDACTED]"

var sensitiveConfigKeys = map[string]struct{}{
	"api_key":           {},
	"authorization":     {},
	"connection_string": {},
	"credential":        {},
	"credentials":       {},
	"dsn":               {},
	"password":          {},
	"passwd":            {},
	"private_key":       {},
	"secret":            {},
	"token":             {},
}

func redactConfig(raw []byte, paths []string) (any, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	value = redactConfigValue(value)
	for _, path := range paths {
		redactConfigPath(value, splitRedactPath(path))
	}
	return value, nil
}

func redactConfigValue(value any) any {
	switch item := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(item))
		for key, child := range item {
			if isSensitiveConfigKey(key) {
				out[key] = redactedValue
				continue
			}
			out[key] = redactConfigValue(child)
		}
		return out
	case []any:
		out := make([]any, len(item))
		for i, child := range item {
			out[i] = redactConfigValue(child)
		}
		return out
	case string:
		return redactURLPassword(item)
	default:
		return value
	}
}

func redactConfigPath(value any, path []string) {
	if len(path) == 0 {
		return
	}
	current, ok := value.(map[string]any)
	if !ok {
		return
	}
	if len(path) == 1 {
		if _, exists := current[path[0]]; exists {
			current[path[0]] = redactedValue
		}
		return
	}
	redactConfigPath(current[path[0]], path[1:])
}

func splitRedactPath(path string) []string {
	raw := strings.Split(path, ".")
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func isSensitiveConfigKey(key string) bool {
	normalized := normalizeSensitiveKey(key)
	if _, ok := sensitiveConfigKeys[normalized]; ok {
		return true
	}
	for _, suffix := range []string{
		"_authorization",
		"_connection_string",
		"_credential",
		"_credentials",
		"_dsn",
		"_api_key",
		"_password",
		"_passwd",
		"_private_key",
		"_secret",
		"_token",
	} {
		if strings.HasSuffix(normalized, suffix) {
			return true
		}
	}
	for _, prefix := range []string{
		"api_key_",
		"authorization_",
		"connection_string_",
		"credential_",
		"credentials_",
		"dsn_",
		"password_",
		"passwd_",
		"private_key_",
		"secret_",
		"token_",
	} {
		if strings.HasPrefix(normalized, prefix) {
			return true
		}
	}
	return false
}

func normalizeSensitiveKey(key string) string {
	raw := []rune(strings.TrimSpace(key))
	var normalized strings.Builder
	var previous rune
	for index, current := range raw {
		switch {
		case current == '-', current == '.', current == ' ', current == '_':
			if normalized.Len() > 0 && previous != '_' {
				normalized.WriteByte('_')
			}
		case unicode.IsUpper(current):
			if index > 0 && previous != '_' && (unicode.IsLower(previous) ||
				unicode.IsDigit(previous) ||
				(unicode.IsUpper(previous) && index+1 < len(raw) &&
					unicode.IsLower(raw[index+1]))) {
				normalized.WriteByte('_')
			}
			normalized.WriteRune(unicode.ToLower(current))
		default:
			normalized.WriteRune(unicode.ToLower(current))
		}
		if current == '-' || current == '.' || current == ' ' || current == '_' {
			previous = '_'
		} else {
			previous = current
		}
	}
	return strings.Trim(normalized.String(), "_")
}

func redactURLPassword(value string) string {
	if !strings.Contains(value, "://") {
		return value
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return redactURLPasswordFallback(value)
	}
	if parsed.User == nil {
		return value
	}
	username := parsed.User.Username()
	if _, ok := parsed.User.Password(); !ok {
		return value
	}
	parsed.User = url.UserPassword(username, redactedValue)
	return parsed.String()
}

func redactURLPasswordFallback(value string) string {
	scheme := strings.Index(value, "://")
	if scheme < 0 {
		return value
	}
	authorityStart := scheme + len("://")
	authorityEnd := len(value)
	if offset := strings.IndexAny(value[authorityStart:], "/?#"); offset >= 0 {
		authorityEnd = authorityStart + offset
	}
	authority := value[authorityStart:authorityEnd]
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return value
	}
	colon := strings.Index(authority[:at], ":")
	if colon < 0 {
		return value
	}
	return value[:authorityStart+colon+1] + redactedValue + value[authorityStart+at:]
}

func redactSnapshot(value any, paths []string) (any, error) {
	out, plain, err := redactJSONTree(value, make(map[uintptr]bool))
	if err != nil {
		return nil, err
	}
	if !plain {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		return redactConfig(raw, paths)
	}
	for _, path := range paths {
		redactConfigPath(out, splitRedactPath(path))
	}
	return out, nil
}

// Typed containers and custom marshalers use the JSON serialization fallback.
func redactJSONTree(value any, visiting map[uintptr]bool) (any, bool, error) {
	switch v := value.(type) {
	case nil, bool, string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		if text, ok := v.(string); ok {
			return redactURLPassword(text), true, nil
		}
		return v, true, nil
	case float32:
		return v, !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0), nil
	case float64:
		return v, !math.IsNaN(v) && !math.IsInf(v, 0), nil
	case map[string]any:
		if v == nil {
			return v, true, nil
		}
		id := reflect.ValueOf(v).Pointer()
		if visiting[id] {
			return nil, false, errors.New("cyclic configuration")
		}
		visiting[id] = true
		defer delete(visiting, id)
		out := make(map[string]any, len(v))
		for key, child := range v {
			// Visit sensitive values too so invalid trees keep their serialization error.
			next, plain, err := redactJSONTree(child, visiting)
			if err != nil || !plain {
				return nil, plain, err
			}
			if isSensitiveConfigKey(key) {
				next = redactedValue
			}
			out[key] = next
		}
		return out, true, nil
	case []any:
		if len(v) == 0 {
			return v, true, nil
		}
		id := reflect.ValueOf(v).Pointer()
		if visiting[id] {
			return nil, false, errors.New("cyclic configuration")
		}
		visiting[id] = true
		defer delete(visiting, id)
		out := make([]any, len(v))
		for i, child := range v {
			next, plain, err := redactJSONTree(child, visiting)
			if err != nil || !plain {
				return nil, plain, err
			}
			out[i] = next
		}
		return out, true, nil
	default:
		return nil, false, nil
	}
}
