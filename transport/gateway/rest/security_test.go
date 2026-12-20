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

package rest_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	stdtls "crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/codesjoy/yggdrasil/v3/transport/gateway/rest"
	"github.com/codesjoy/yggdrasil/v3/transport/support/peer"
	"github.com/codesjoy/yggdrasil/v3/transport/support/security"
	"github.com/codesjoy/yggdrasil/v3/transport/support/security/insecure"
	"github.com/codesjoy/yggdrasil/v3/transport/support/security/local"
	ytls "github.com/codesjoy/yggdrasil/v3/transport/support/security/tls"
)

type gatewaySecurityProfile struct {
	build func(security.BuildSpec) (security.Material, error)
}

func (gatewaySecurityProfile) Name() string { return "test" }
func (gatewaySecurityProfile) Type() string { return "test" }
func (p gatewaySecurityProfile) Build(spec security.BuildSpec) (security.Material, error) {
	return p.build(spec)
}

type gatewayRequestAuth func(*http.Request) (security.AuthInfo, error)

func (f gatewayRequestAuth) AuthenticateRequest(r *http.Request) (security.AuthInfo, error) {
	return f(r)
}

func gatewayInsecureAuth(*http.Request) (security.AuthInfo, error) {
	return security.BasicAuthInfo{Type: "test"}, nil
}

func TestGatewaySecurityMaterialValidation(t *testing.T) {
	buildErr := errors.New("profile build failed")
	for _, tt := range []struct {
		name     string
		material security.Material
		cause    error
		reason   string
	}{
		{name: "build error", cause: buildErr, reason: "cannot build"},
		{name: "missing authenticator", reason: "missing request authenticator"},
		{
			name: "unknown mode",
			material: security.Material{
				Mode: "unknown", RequestAuth: gatewayRequestAuth(gatewayInsecureAuth),
			},
			reason: "unsupported security mode",
		},
		{
			name: "missing tls config",
			material: security.Material{
				Mode: security.ModeTLS, RequestAuth: gatewayRequestAuth(gatewayInsecureAuth),
			},
			reason: "missing server tls config",
		},
		{
			name: "missing certificate",
			material: security.Material{
				Mode: security.ModeTLS, RequestAuth: gatewayRequestAuth(gatewayInsecureAuth),
				ServerTLS: &stdtls.Config{MinVersion: stdtls.VersionTLS12},
			},
			reason: "missing server certificate",
		},
		{
			name: "empty certificate",
			material: security.Material{
				Mode: security.ModeTLS, RequestAuth: gatewayRequestAuth(gatewayInsecureAuth),
				ServerTLS: &stdtls.Config{
					MinVersion: stdtls.VersionTLS12, Certificates: []stdtls.Certificate{{}},
				},
			},
			reason: "missing server certificate",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			profile := gatewaySecurityProfile{
				build: func(spec security.BuildSpec) (security.Material, error) {
					assert.Equal(t, security.BuildSpec{
						Protocol: "http", Side: security.SideServer,
					}, spec)
					return tt.material, tt.cause
				},
			}
			srv, err := rest.NewServer(&rest.Config{SecurityProfile: "test"},
				rest.WithSecurityProfiles(map[string]security.Profile{"test": profile}))
			assert.Nil(t, srv)
			var diagnostic interface{ DiagnosticContext() map[string]string }
			require.ErrorAs(t, err, &diagnostic)
			fields := diagnostic.DiagnosticContext()
			assert.Equal(t, "yggdrasil.transports.http.rest.security_profile", fields["target"])
			assert.Equal(t, "test", fields["profile"])
			assert.Contains(t, fields["reason"], tt.reason)
			assert.NotEmpty(t, fields["fix"])
			assert.ErrorContains(t, err, tt.reason)
			assert.NotContains(t, fields, "stage")
			assert.NotContains(t, fields, "code")
			if tt.cause != nil {
				assert.ErrorIs(t, err, tt.cause)
			} else {
				assert.Nil(t, errors.Unwrap(err))
			}
		})
	}
	t.Run("unknown profile", func(t *testing.T) {
		_, err := rest.NewServer(&rest.Config{SecurityProfile: "missing"})
		var diagnostic interface{ DiagnosticContext() map[string]string }
		require.ErrorAs(t, err, &diagnostic)
		assert.Equal(t, "missing", diagnostic.DiagnosticContext()["profile"])
		assert.Equal(t, "security profile not found", diagnostic.DiagnosticContext()["reason"])
		assert.Nil(t, errors.Unwrap(err))
	})
}

func TestGatewayCertificateCallbacks(t *testing.T) {
	for _, cfg := range []*stdtls.Config{
		{
			MinVersion: stdtls.VersionTLS12,
			GetCertificate: func(*stdtls.ClientHelloInfo) (*stdtls.Certificate, error) {
				return nil, errors.New("test certificate callback")
			},
		},
		{
			MinVersion: stdtls.VersionTLS12,
			GetConfigForClient: func(*stdtls.ClientHelloInfo) (*stdtls.Config, error) {
				return nil, errors.New("test config callback")
			},
		},
	} {
		profile := gatewaySecurityProfile{
			build: func(security.BuildSpec) (security.Material, error) {
				return security.Material{
					Mode: security.ModeTLS, ServerTLS: cfg,
					RequestAuth: gatewayRequestAuth(gatewayInsecureAuth),
				}, nil
			},
		}
		_, err := rest.NewServer(&rest.Config{SecurityProfile: "test"},
			rest.WithSecurityProfiles(map[string]security.Profile{"test": profile}))
		require.NoError(t, err)
	}
}

func TestGatewayPlaintextSecurity(t *testing.T) {
	for _, tt := range []struct {
		name     string
		provider security.Provider
		remote   string
		wantCode int
		wantAuth string
	}{
		{name: "default", remote: "192.0.2.1:1234", wantCode: 200, wantAuth: "insecure"},
		{
			name: "insecure", provider: insecure.BuiltinProvider(),
			remote: "192.0.2.1:1234", wantCode: 200, wantAuth: "insecure",
		},
		{
			name: "local", provider: local.BuiltinProvider(),
			remote: "127.0.0.1:1234", wantCode: 200, wantAuth: "local",
		},
		{
			name: "local rejects remote socket", provider: local.BuiltinProvider(),
			remote: "192.0.2.1:1234", wantCode: 403,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &rest.Config{TrustedProxyCIDRs: []string{"192.0.2.0/24"}}
			var opts []rest.Option
			if tt.provider != nil {
				profile, err := tt.provider.Compile("test", nil)
				require.NoError(t, err)
				cfg.SecurityProfile = "test"
				opts = append(opts, rest.WithSecurityProfiles(map[string]security.Profile{
					"test": profile,
				}))
			}
			srv, err := rest.NewServer(cfg, opts...)
			require.NoError(t, err)
			called := false
			srv.RawHandle(http.MethodGet, "/", func(w http.ResponseWriter, r *http.Request) {
				called = true
				p, ok := peer.FromContext(r.Context())
				require.True(t, ok)
				assert.Equal(t, tt.wantAuth, p.AuthInfo.AuthType())
				assert.Nil(t, ytls.SPIFFEIDFromPeer(p))
				w.WriteHeader(http.StatusOK)
			})
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remote
			req.Header.Set("X-Forwarded-For", "127.0.0.1")
			req.Header.Set("X-Client-Cert-Uri", "spiffe://example.test/spoofed")
			rec := httptest.NewRecorder()
			srv.(http.Handler).ServeHTTP(rec, req)
			assert.Equal(t, tt.wantCode, rec.Code)
			assert.Equal(t, tt.wantCode == http.StatusOK, called)
		})
	}
}

func TestGatewayPeerVisibleBeforeMiddleware(t *testing.T) {
	const identity = "spiffe://example.test/workload"
	id, err := url.Parse(identity)
	require.NoError(t, err)
	var calls int
	var firstPeer *peer.Peer
	checkPeer := func(r *http.Request) {
		p, ok := peer.FromContext(r.Context())
		require.True(t, ok)
		id := ytls.SPIFFEIDFromPeer(p)
		require.NotNil(t, id)
		assert.Equal(t, identity, id.String())
		assert.Equal(t, "198.51.100.8:0", p.Addr.String())
		if firstPeer == nil {
			firstPeer = p
		} else {
			assert.Same(t, firstPeer, p)
		}
		calls++
	}
	providers := map[string]rest.Provider{}
	for _, name := range []string{"all", "rpc", "web"} {
		providers[name] = rest.NewProvider(name, func() func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					checkPeer(r)
					next.ServeHTTP(w, r)
				})
			}
		})
	}
	var authCalls int
	profile := gatewaySecurityProfile{
		build: func(security.BuildSpec) (security.Material, error) {
			return security.Material{
				Mode: security.ModeInsecure,
				RequestAuth: gatewayRequestAuth(func(r *http.Request) (security.AuthInfo, error) {
					authCalls++
					assert.Equal(t, "127.0.0.1:1234", r.RemoteAddr)
					return ytls.AuthInfo{State: stdtls.ConnectionState{
						PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{id}}},
					}}, nil
				}),
			}, nil
		},
	}
	cfg := &rest.Config{SecurityProfile: "test", TrustedProxyCIDRs: []string{"127.0.0.1"}}
	cfg.Middleware.All = []string{"all"}
	cfg.Middleware.RPC = []string{"rpc"}
	cfg.Middleware.Web = []string{"web"}
	srv, err := rest.NewServer(cfg, rest.WithMiddlewareProviders(providers),
		rest.WithSecurityProfiles(map[string]security.Profile{"test": profile}))
	require.NoError(t, err)
	srv.RPCHandle(
		http.MethodGet,
		"/rpc",
		func(_ http.ResponseWriter, r *http.Request) (any, error) {
			checkPeer(r)
			return wrapperspb.String("ok"), nil
		},
	)
	srv.RawHandle(http.MethodGet, "/web", func(_ http.ResponseWriter, r *http.Request) {
		checkPeer(r)
	})
	for _, path := range []string{"/rpc", "/web"} {
		firstPeer = nil
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-For", "198.51.100.8")
		rec := httptest.NewRecorder()
		srv.(http.Handler).ServeHTTP(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code)
	}
	assert.Equal(t, 6, calls)
	assert.Equal(t, 2, authCalls)
}

func TestGatewayRequestAuthenticationFailure(t *testing.T) {
	profile := gatewaySecurityProfile{
		build: func(security.BuildSpec) (security.Material, error) {
			return security.Material{
				Mode: security.ModeInsecure,
				RequestAuth: gatewayRequestAuth(func(*http.Request) (security.AuthInfo, error) {
					return nil, errors.New("private authentication detail")
				}),
			}, nil
		},
	}
	cfg := &rest.Config{SecurityProfile: "test"}
	cfg.Middleware.All = []string{"unexpected"}
	srv, err := rest.NewServer(cfg,
		rest.WithSecurityProfiles(map[string]security.Profile{"test": profile}),
		rest.WithMiddlewareProviders(map[string]rest.Provider{
			"unexpected": rest.NewProvider("unexpected", func() func(http.Handler) http.Handler {
				return func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						t.Error("middleware ran after authentication failed")
						next.ServeHTTP(w, r)
					})
				}
			}),
		}))
	require.NoError(t, err)
	srv.RawHandle(http.MethodGet, "/web", func(http.ResponseWriter, *http.Request) {
		t.Error("raw handler ran after authentication failed")
	})
	srv.RPCHandle(http.MethodGet, "/rpc", func(http.ResponseWriter, *http.Request) (any, error) {
		t.Error("RPC handler ran after authentication failed")
		return wrapperspb.String("unexpected"), nil
	})
	for _, path := range []string{"/web", "/rpc"} {
		rec := httptest.NewRecorder()
		srv.(http.Handler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, "Forbidden\n", rec.Body.String())
	}
}

type gatewayCertificates struct {
	profile    security.Profile
	clientTLS  *stdtls.Config
	serverTLS  *stdtls.Config
	clientCert stdtls.Certificate
}

func newGatewayCertificates(t *testing.T, mutual bool) gatewayCertificates {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "gateway test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	require.NoError(t, err)
	dir := t.TempDir()
	writePEM := func(name, kind string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{
			Type: kind, Bytes: data,
		}), 0o600))
		return path
	}
	caFile := writePEM("ca.pem", "CERTIFICATE", caDER)
	issue := func(serial int64, client bool) (string, string, stdtls.Certificate) {
		t.Helper()
		leafKey, keyErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, keyErr)
		cert := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			NotBefore:    now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
			KeyUsage:    x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		}
		if client {
			id, parseErr := url.Parse("spiffe://example.test/gateway-client")
			require.NoError(t, parseErr)
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
			cert.URIs = []*url.URL{id}
		}
		der, certErr := x509.CreateCertificate(rand.Reader, cert, ca, &leafKey.PublicKey, key)
		require.NoError(t, certErr)
		privateDER, keyErr := x509.MarshalECPrivateKey(leafKey)
		require.NoError(t, keyErr)
		prefix := big.NewInt(serial).String()
		certFile := writePEM(prefix+"-cert.pem", "CERTIFICATE", der)
		keyFile := writePEM(prefix+"-key.pem", "EC PRIVATE KEY", privateDER)
		pair, pairErr := stdtls.LoadX509KeyPair(certFile, keyFile)
		require.NoError(t, pairErr)
		return certFile, keyFile, pair
	}
	certFile, keyFile, _ := issue(2, false)
	_, _, clientCert := issue(3, true)
	serverConfig := map[string]any{"cert_file": certFile, "key_file": keyFile}
	if mutual {
		serverConfig["client_ca_file"] = caFile
		serverConfig["require_client_cert"] = true
	}
	profile, err := ytls.BuiltinProvider().Compile("test", map[string]any{"server": serverConfig})
	require.NoError(t, err)
	material, err := profile.Build(security.BuildSpec{Protocol: "http", Side: security.SideServer})
	require.NoError(t, err)
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: caDER,
	})))
	return gatewayCertificates{
		profile: profile, clientCert: clientCert, serverTLS: material.ServerTLS,
		clientTLS: &stdtls.Config{MinVersion: stdtls.VersionTLS12, RootCAs: pool},
	}
}

func startGateway(t *testing.T, srv rest.Server) string {
	t.Helper()
	require.NoError(t, srv.Start())
	done := make(chan error, 1)
	go func() { done <- srv.Serve() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, srv.Stop(ctx))
		require.NoError(t, srv.Stop(ctx))
		select {
		case err := <-done:
			assert.ErrorIs(t, err, http.ErrServerClosed)
		case <-ctx.Done():
			t.Error("gateway did not stop")
		}
	})
	return srv.Info().GetAddress()
}

func TestGatewayTLSAndMTLS(t *testing.T) {
	for _, mutual := range []bool{false, true} {
		name := "tls"
		if mutual {
			name = "mtls"
		}
		t.Run(name, func(t *testing.T) {
			certs := newGatewayCertificates(t, mutual)
			srv, err := rest.NewServer(&rest.Config{Host: "127.0.0.1", SecurityProfile: "test"},
				rest.WithSecurityProfiles(map[string]security.Profile{"test": certs.profile}))
			require.NoError(t, err)
			var calls atomic.Int64
			srv.RawHandle(http.MethodGet, "/", func(w http.ResponseWriter, r *http.Request) {
				p, ok := peer.FromContext(r.Context())
				if !ok {
					t.Error("peer missing")
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				state, ok := ytls.StateFromAuthInfo(p.AuthInfo)
				assert.True(t, ok)
				assert.True(t, state.HandshakeComplete)
				if mutual {
					id := ytls.SPIFFEIDFromPeer(p)
					if assert.NotNil(t, id) {
						assert.Equal(t, "spiffe://example.test/gateway-client", id.String())
					}
					assert.NotEmpty(t, state.VerifiedChains)
				}
				assert.NotNil(t, p.LocalAddr)
				calls.Add(1)
				w.WriteHeader(http.StatusNoContent)
			})
			address := startGateway(t, srv)
			clientConfig := certs.clientTLS.Clone()
			if mutual {
				clientConfig.Certificates = []stdtls.Certificate{certs.clientCert}
			}
			transport := &http.Transport{TLSClientConfig: clientConfig}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			resp, err := client.Get("https://" + address + "/")
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, http.StatusNoContent, resp.StatusCode)
			if mutual {
				foreign := newGatewayCertificates(t, true)
				for _, certificates := range [][]stdtls.Certificate{nil, {foreign.clientCert}} {
					transport := &http.Transport{TLSClientConfig: certs.clientTLS.Clone()}
					transport.TLSClientConfig.Certificates = certificates
					client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
					resp, err := client.Get("https://" + address + "/")
					if resp != nil {
						_ = resp.Body.Close()
					}
					transport.CloseIdleConnections()
					var requestErr *url.Error
					assert.ErrorAs(t, err, &requestErr)
					assert.Nil(t, resp)
					assert.EqualValues(t, 1, calls.Load())
				}
			}
			assert.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestGatewayTLSProfilesAreIsolated(t *testing.T) {
	first, second := newGatewayCertificates(t, false), newGatewayCertificates(t, false)
	for i, certs := range []gatewayCertificates{first, second} {
		material := security.Material{
			Mode: security.ModeTLS, ServerTLS: certs.serverTLS,
			RequestAuth: gatewayRequestAuth(gatewayInsecureAuth),
		}
		profile := gatewaySecurityProfile{
			build: func(security.BuildSpec) (security.Material, error) { return material, nil },
		}
		profiles := map[string]security.Profile{"test": profile}
		srv, err := rest.NewServer(&rest.Config{Host: "127.0.0.1", SecurityProfile: "test"},
			rest.WithSecurityProfiles(profiles))
		require.NoError(t, err)
		delete(profiles, "test")
		// A provider's later config mutation must not change a constructed gateway.
		certs.serverTLS.Certificates = nil
		srv.RawHandle(http.MethodGet, "/", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		})
		address := startGateway(t, srv)
		transport := &http.Transport{TLSClientConfig: certs.clientTLS}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
		resp, err := client.Get("https://" + address + "/")
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		wrongTransport := &http.Transport{TLSClientConfig: &stdtls.Config{
			MinVersion: stdtls.VersionTLS12,
			RootCAs:    []gatewayCertificates{second, first}[i].clientTLS.RootCAs,
		}}
		client = &http.Client{Transport: wrongTransport, Timeout: 5 * time.Second}
		resp, err = client.Get("https://" + address + "/")
		if resp != nil {
			_ = resp.Body.Close()
		}
		wrongTransport.CloseIdleConnections()
		var unknownAuthority x509.UnknownAuthorityError
		assert.ErrorAs(t, err, &unknownAuthority)
	}
}

func TestGatewayStopBeforeServeClosesListener(t *testing.T) {
	certs := newGatewayCertificates(t, false)
	srv, err := rest.NewServer(&rest.Config{Host: "127.0.0.1", SecurityProfile: "test"},
		rest.WithSecurityProfiles(map[string]security.Profile{"test": certs.profile}))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	address := srv.Info().GetAddress()
	require.NoError(t, srv.Stop(context.Background()))
	require.NoError(t, srv.Stop(context.Background()))
	probe, err := net.Listen("tcp", address)
	require.NoError(t, err)
	require.NoError(t, probe.Close())
	assert.ErrorIs(t, srv.Serve(), http.ErrServerClosed)
}

func TestGatewayTLSStartFailureReleasesListener(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := probe.Addr().String()
	port := probe.Addr().(*net.TCPAddr).Port
	require.NoError(t, probe.Close())
	certs := newGatewayCertificates(t, false)
	cfg := &rest.Config{
		Host: "127.0.0.1", Port: port, AdvertiseAddress: "missing-port", SecurityProfile: "test",
	}
	srv, err := rest.NewServer(cfg,
		rest.WithSecurityProfiles(map[string]security.Profile{"test": certs.profile}))
	require.NoError(t, err)
	assert.ErrorContains(t, srv.Start(), "missing port")
	assert.Equal(t, address, srv.Info().GetAddress())
	probe, err = net.Listen("tcp", address)
	require.NoError(t, err)
	require.NoError(t, probe.Close())
	cfg.AdvertiseAddress = ""
	require.NoError(t, srv.Start())
	require.NoError(t, srv.Stop(context.Background()))
}
