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
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	stdtls "crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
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
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/codesjoy/yggdrasil/v3/capabilities"
	configtest "github.com/codesjoy/yggdrasil/v3/config/testutil"
	"github.com/codesjoy/yggdrasil/v3/internal/instance"
	"github.com/codesjoy/yggdrasil/v3/internal/remotelog"
	"github.com/codesjoy/yggdrasil/v3/module"
	xotel "github.com/codesjoy/yggdrasil/v3/observability/otel"
	"github.com/codesjoy/yggdrasil/v3/rpc/interceptor"
	"github.com/codesjoy/yggdrasil/v3/transport/support/peer"
	ytls "github.com/codesjoy/yggdrasil/v3/transport/support/security/tls"
)

func isolationConfig(namespace string) map[string]any {
	return map[string]any{
		"yggdrasil": map[string]any{
			"admin": map[string]any{
				"application": map[string]any{
					"namespace": namespace,
					"version":   "1.2.3",
					"region":    "r1",
					"zone":      "z1",
					"campus":    "c1",
					"metadata": map[string]any{
						"owner": namespace,
					},
				},
				"governor": map[string]any{
					"port": 0,
				},
			},
		},
	}
}

func otelRegistration(
	tracer trace.TracerProvider,
	meter metric.MeterProvider,
) CapabilityRegistration {
	return CapabilityRegistration{
		Name: "test.otel.providers",
		Capabilities: func() []module.Capability {
			return []module.Capability{
				{
					Spec: capabilities.TracerProviderSpec,
					Name: "test-tracer",
					Value: xotel.TracerProviderBuilder(func(string) trace.TracerProvider {
						return tracer
					}),
				},
				{
					Spec: capabilities.MeterProviderSpec,
					Name: "test-meter",
					Value: xotel.MeterProviderBuilder(func(string) metric.MeterProvider {
						return meter
					}),
				},
			}
		},
	}
}

func telemetryConfig(namespace string) map[string]any {
	cfg := isolationConfig(namespace)
	ygg := cfg["yggdrasil"].(map[string]any)
	ygg["observability"] = map[string]any{
		"telemetry": map[string]any{
			"tracer": "test-tracer",
			"meter":  "test-meter",
		},
	}
	return cfg
}

func TestAppLocalRuntimeDoesNotMutateProcessGlobals(t *testing.T) {
	oldLogger := slog.Default()
	oldTracer := otel.GetTracerProvider()
	oldMeter := otel.GetMeterProvider()
	oldPropagator := otel.GetTextMapPropagator()
	oldRemote := remotelog.Logger()
	oldInstance := instance.ProcessDefaultSnapshot()

	tracerA := tracenoop.NewTracerProvider()
	meterA := metricnoop.NewMeterProvider()
	tracerB := tracenoop.NewTracerProvider()
	meterB := metricnoop.NewMeterProvider()

	appA, _ := newTestAppWithConfig(
		t,
		"app-a",
		telemetryConfig("ns-a"),
		WithCapabilityRegistrations(otelRegistration(tracerA, meterA)),
	)
	appB, _ := newTestAppWithConfig(
		t,
		"app-b",
		telemetryConfig("ns-b"),
		WithCapabilityRegistrations(otelRegistration(tracerB, meterB)),
	)
	t.Cleanup(func() {
		_ = appA.Stop(context.Background())
		_ = appB.Stop(context.Background())
	})

	require.NoError(t, appA.Prepare(context.Background()))
	require.NoError(t, appB.Prepare(context.Background()))

	assert.Same(t, oldLogger, slog.Default())
	assert.Same(t, oldTracer, otel.GetTracerProvider())
	assert.Same(t, oldMeter, otel.GetMeterProvider())
	assert.Same(t, oldPropagator, otel.GetTextMapPropagator())
	assert.Same(t, oldRemote, remotelog.Logger())
	assert.Equal(t, oldInstance, instance.ProcessDefaultSnapshot())

	rtA := appA.Runtime()
	rtB := appB.Runtime()
	require.NotNil(t, rtA)
	require.NotNil(t, rtB)
	assert.Equal(t, "app-a", rtA.Identity().AppName)
	assert.Equal(t, "ns-a", rtA.Identity().Namespace)
	assert.Equal(t, "app-b", rtB.Identity().AppName)
	assert.Equal(t, "ns-b", rtB.Identity().Namespace)
	assert.Equal(t, tracerA, rtA.TracerProvider())
	assert.Equal(t, meterA, rtA.MeterProvider())
	assert.Equal(t, tracerB, rtB.TracerProvider())
	assert.Equal(t, meterB, rtB.MeterProvider())
	assert.NotSame(t, rtA.Logger(), rtB.Logger())
}

func TestAppRuntimeLoggingProvidersIgnoreGlobalDefault(t *testing.T) {
	var global bytes.Buffer
	oldDefault := slog.Default()
	t.Cleanup(func() { slog.SetDefault(oldDefault) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&global, nil)))

	configData := minimalV3Config("grpc")
	yggdrasilConfig := configData["yggdrasil"].(map[string]any)
	yggdrasilConfig["extensions"] = map[string]any{
		"interceptors": map[string]any{
			"unary_server": []any{"logging"},
		},
	}
	httpConfig := yggdrasilConfig["transports"].(map[string]any)["http"].(map[string]any)
	httpConfig["rest"] = map[string]any{
		"enabled": true,
		"middleware": map[string]any{
			"all": []any{"logger"},
		},
	}
	app, _ := newTestAppWithConfig(t, "logging-isolation", configData)
	t.Cleanup(func() { _ = app.Stop(context.Background()) })
	require.NoError(t, app.Prepare(context.Background()))
	snapshot := app.currentRuntimeSnapshot()
	require.NotNil(t, snapshot)
	global.Reset()

	unaryProvider := snapshot.UnaryServerInterceptorProviders["logging"]
	require.NotNil(t, unaryProvider)
	_, err := unaryProvider.New()(
		context.Background(),
		"request",
		&interceptor.UnaryServerInfo{FullMethod: "/test.Service/Method"},
		func(context.Context, interface{}) (interface{}, error) {
			return "response", nil
		},
	)
	require.NoError(t, err)

	restProvider := snapshot.RESTMiddlewareProviders()["logger"]
	require.NotNil(t, restProvider)
	handler := restProvider.Build()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	handler.ServeHTTP(
		httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/", nil),
	)

	require.Empty(t, global.String())
	assert.NotSame(t, oldDefault, app.Runtime().Logger())
	require.NoError(t, app.Stop(context.Background()))
	require.Empty(t, global.String())
}

func TestAppIdentityAvailableAfterPrepare(t *testing.T) {
	app, _ := newTestAppWithConfig(t, "identity-app", isolationConfig("identity-ns"))
	t.Cleanup(func() { _ = app.Stop(context.Background()) })

	_, ok := app.Identity()
	require.False(t, ok)
	require.NoError(t, app.Prepare(context.Background()))

	identity, ok := app.Identity()
	require.True(t, ok)
	assert.Equal(t, "identity-app", identity.AppName)
	assert.Equal(t, "identity-ns", identity.Namespace)
	assert.Equal(t, "1.2.3", identity.Version)
	assert.Equal(t, "identity-ns", identity.Metadata["owner"])
	identity.Metadata["owner"] = "mutated"

	again, ok := app.Identity()
	require.True(t, ok)
	assert.Equal(t, "identity-ns", again.Metadata["owner"])
}

func TestProcessDefaultsLeaseConflictDoesNotStopLosingApp(t *testing.T) {
	appA, _ := newTestAppWithConfig(
		t,
		"process-a",
		isolationConfig("default"),
		WithProcessDefaults(true),
	)
	appB, _ := newTestAppWithConfig(
		t,
		"process-b",
		isolationConfig("default"),
		WithProcessDefaults(true),
	)
	t.Cleanup(func() {
		_ = appA.Stop(context.Background())
		_ = appB.Stop(context.Background())
	})

	require.NoError(t, appA.Prepare(context.Background()))
	err := appB.Prepare(context.Background())
	require.ErrorIs(t, err, ErrProcessDefaultsAlreadyInstalled)
	appB.mu.Lock()
	assert.Equal(t, lifecycleStateNew, appB.state)
	appB.mu.Unlock()

	require.NoError(t, appA.Stop(context.Background()))
	require.NoError(t, appB.Prepare(context.Background()))
}

func TestProcessDefaultsRestoreGlobalsAndReleaseGuardOnShutdownError(t *testing.T) {
	oldLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	oldTracer := tracenoop.NewTracerProvider()
	oldMeter := metricnoop.NewMeterProvider()
	oldPropagator := propagation.TraceContext{}
	oldRemote := slog.New(slog.NewTextHandler(io.Discard, nil))
	oldInstance := instance.Snapshot{
		AppName: "old-app",
		Config: instance.Config{
			Namespace: "old-ns",
			Metadata:  map[string]string{},
		},
	}

	prevLogger := slog.Default()
	prevTracer := otel.GetTracerProvider()
	prevMeter := otel.GetMeterProvider()
	prevPropagator := otel.GetTextMapPropagator()
	prevRemote := remotelog.Logger()
	prevInstance := instance.ProcessDefaultSnapshot()
	t.Cleanup(func() {
		slog.SetDefault(prevLogger)
		otel.SetTracerProvider(prevTracer)
		otel.SetMeterProvider(prevMeter)
		otel.SetTextMapPropagator(prevPropagator)
		remotelog.SetLogger(prevRemote)
		instance.RestoreProcessDefault(prevInstance)
	})

	slog.SetDefault(oldLogger)
	otel.SetTracerProvider(oldTracer)
	otel.SetMeterProvider(oldMeter)
	otel.SetTextMapPropagator(oldPropagator)
	remotelog.SetLogger(oldRemote)
	instance.RestoreProcessDefault(oldInstance)

	var tracerShutdowns int32
	tracerErr := errors.New("shutdown tracer")
	tracer := &failingShutdownTracerProvider{
		TracerProvider: tracenoop.NewTracerProvider(),
		shutdowns:      &tracerShutdowns,
		err:            tracerErr,
	}
	meter := metricnoop.NewMeterProvider()

	app, _ := newTestAppWithConfig(
		t,
		"process-restore",
		telemetryConfig("restore-ns"),
		WithProcessDefaults(true),
		WithCapabilityRegistrations(otelRegistration(tracer, meter)),
	)

	require.NoError(t, app.Prepare(context.Background()))
	require.NotSame(t, oldLogger, slog.Default())
	assert.Equal(t, "process-restore", instance.ProcessDefaultSnapshot().AppName)

	err := app.Stop(context.Background())
	require.ErrorIs(t, err, tracerErr)
	assert.Equal(t, int32(1), atomic.LoadInt32(&tracerShutdowns))
	assert.Same(t, oldLogger, slog.Default())
	assert.Equal(t, oldTracer, otel.GetTracerProvider())
	assert.Equal(t, oldMeter, otel.GetMeterProvider())
	assert.Equal(t, oldPropagator, otel.GetTextMapPropagator())
	assert.Same(t, oldRemote, remotelog.Logger())
	assert.Equal(t, oldInstance, instance.ProcessDefaultSnapshot())

	next, _ := newTestAppWithConfig(
		t,
		"process-next",
		isolationConfig("next-ns"),
		WithProcessDefaults(true),
	)
	t.Cleanup(func() { _ = next.Stop(context.Background()) })
	require.NoError(t, next.Prepare(context.Background()))
}

type failingShutdownTracerProvider struct {
	trace.TracerProvider
	shutdowns *int32
	err       error
}

func (p *failingShutdownTracerProvider) Shutdown(context.Context) error {
	atomic.AddInt32(p.shutdowns, 1)
	return p.err
}

type appGatewayCertificates struct {
	serverConfig map[string]any
	clientTLS    *stdtls.Config
	clientCert   stdtls.Certificate
}

func newAppGatewayCertificates(t *testing.T) appGatewayCertificates {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	id, err := url.Parse("spiffe://example.test/app-client")
	require.NoError(t, err)
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, URIs: []*url.URL{id},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	require.NoError(t, err)
	privateDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: privateDER})
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(certFile, certPEM, 0o600))
	require.NoError(t, os.WriteFile(keyFile, keyPEM, 0o600))
	pair, err := stdtls.X509KeyPair(certPEM, keyPEM)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(certPEM))
	return appGatewayCertificates{
		serverConfig: map[string]any{
			"cert_file": certFile, "key_file": keyFile,
			"client_ca_file": certFile, "require_client_cert": true,
		},
		clientTLS:  &stdtls.Config{MinVersion: stdtls.VersionTLS12, RootCAs: pool},
		clientCert: pair,
	}
}

func TestRESTTLSProfilesAcrossApps(t *testing.T) {
	certificates := []appGatewayCertificates{
		newAppGatewayCertificates(t), newAppGatewayCertificates(t),
	}
	for i, certs := range certificates {
		// Keep the configured port occupied throughout Prepare and installation.
		probe, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = probe.Close() })
		address := probe.Addr().String()
		ct := configtest.New(t)
		ct.Set("yggdrasil.server.transports", []string{})
		ct.Set("yggdrasil.admin.governor.host", "127.0.0.1")
		ct.Set("yggdrasil.admin.governor.port", 0)
		ct.Set("yggdrasil.transports.http.rest", map[string]any{
			"host": "127.0.0.1", "port": probe.Addr().(*net.TCPAddr).Port,
			"security_profile": "gateway",
		})
		ct.Set("yggdrasil.transports.security.profiles.gateway", map[string]any{
			"type": "tls", "config": map[string]any{"server": certs.serverConfig},
		})
		a, err := New("gateway-app-"+big.NewInt(int64(i)).String(),
			WithConfigManager(ct.Manager()))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, a.Stop(context.Background())) })
		require.NoError(t, a.Prepare(context.Background()))
		profiles := a.Snapshot().RESTSecurityProfiles()
		require.NotNil(t, profiles["gateway"])
		delete(profiles, "gateway")
		require.NoError(t, a.InstallBusiness(&BusinessBundle{
			RawHTTP: []RawHTTPBinding{{
				Method: http.MethodGet, Path: "/",
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					p, ok := peer.FromContext(r.Context())
					assert.True(t, ok)
					assert.NotNil(t, ytls.SPIFFEIDFromPeer(p))
					w.WriteHeader(http.StatusNoContent)
				}),
			}},
		}))
		require.NoError(t, probe.Close())
		require.NoError(t, a.Start(context.Background()))
		clientTLS := certs.clientTLS.Clone()
		clientTLS.Certificates = []stdtls.Certificate{certs.clientCert}
		transport := &http.Transport{TLSClientConfig: clientTLS}
		t.Cleanup(transport.CloseIdleConnections)
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
		resp, err := client.Get("https://" + address + "/")
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		foreignTLS := clientTLS.Clone()
		foreignTLS.Certificates = []stdtls.Certificate{certificates[1-i].clientCert}
		foreignTransport := &http.Transport{TLSClientConfig: foreignTLS}
		t.Cleanup(foreignTransport.CloseIdleConnections)
		foreignClient := &http.Client{Transport: foreignTransport, Timeout: 5 * time.Second}
		resp, err = foreignClient.Get("https://" + address + "/")
		if resp != nil {
			_ = resp.Body.Close()
		}
		var requestErr *url.Error
		assert.ErrorAs(t, err, &requestErr)
		assert.Nil(t, resp)
	}
}
