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

package rest

import (
	"fmt"
	"maps"
	"net/http"

	"github.com/codesjoy/yggdrasil/v3/transport/support/peer"
	"github.com/codesjoy/yggdrasil/v3/transport/support/security"
	"github.com/codesjoy/yggdrasil/v3/transport/support/security/insecure"
)

// WithSecurityProfiles supplies App-scoped security profiles. A nil or empty map
// permits only the default insecure mode when Config.SecurityProfile is empty.
func WithSecurityProfiles(profiles map[string]security.Profile) Option {
	return func(s *ServeMux) {
		s.securityProfiles = maps.Clone(profiles)
	}
}

func (s *ServeMux) configureSecurity() error {
	name := s.cfg.SecurityProfile
	profile := s.securityProfiles[name]
	if name == "" {
		var err error
		profile, err = insecure.BuiltinProvider().Compile("", nil)
		if err != nil {
			return restSecurityError(name, "cannot compile insecure profile", err)
		}
	}
	if profile == nil {
		return restSecurityError(name, "security profile not found", nil)
	}
	material, err := profile.Build(security.BuildSpec{
		Protocol: "http",
		Side:     security.SideServer,
	})
	if err != nil {
		return restSecurityError(name, "cannot build security material", err)
	}
	if material.RequestAuth == nil {
		return restSecurityError(name, "security material missing request authenticator", nil)
	}
	switch material.Mode {
	case security.ModeInsecure, security.ModeLocal:
	case security.ModeTLS:
		cfg := material.ServerTLS
		if cfg == nil {
			return restSecurityError(name, "tls material missing server tls config", nil)
		}
		hasCertificate := cfg.GetCertificate != nil || cfg.GetConfigForClient != nil
		for _, cert := range cfg.Certificates {
			if len(cert.Certificate) > 0 && len(cert.Certificate[0]) > 0 && cert.PrivateKey != nil {
				hasCertificate = true
				break
			}
		}
		if !hasCertificate {
			return restSecurityError(name, "tls material missing server certificate", nil)
		}
		material.ServerTLS = cfg.Clone()
	default:
		return restSecurityError(name, "unsupported security mode", nil)
	}
	s.securityMaterial = material
	return nil
}

type securityError struct {
	profile string
	reason  string
	cause   error
}

func restSecurityError(name, reason string, cause error) error {
	return &securityError{profile: name, reason: reason, cause: cause}
}

func (e *securityError) Error() string {
	return fmt.Sprintf("REST security profile %q: %s", e.profile, e.reason)
}

// Unwrap returns the original security provider error, when present.
func (e *securityError) Unwrap() error {
	return e.cause
}

// DiagnosticContext describes the security failure without assigning an assembly stage.
func (e *securityError) DiagnosticContext() map[string]string {
	return map[string]string{
		"target":  "yggdrasil.transports.http.rest.security_profile",
		"profile": e.profile,
		"reason":  e.reason,
		"fix":     "configure an HTTP server security profile with request authentication",
	}
}

func (s *ServeMux) authenticatePeer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authInfo, err := s.securityMaterial.RequestAuth.AuthenticateRequest(r)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		p := s.getPeer(r)
		p.AuthInfo = authInfo
		next.ServeHTTP(w, r.WithContext(peer.WithContext(r.Context(), p)))
	})
}
