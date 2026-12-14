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

package rpchttp

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/codesjoy/yggdrasil/v3/observability/stats"
	"github.com/codesjoy/yggdrasil/v3/rpc/metadata"
	remote "github.com/codesjoy/yggdrasil/v3/transport"
	transportmeta "github.com/codesjoy/yggdrasil/v3/transport/internal/httpmeta"
	"github.com/codesjoy/yggdrasil/v3/transport/support/marshaler"
	"github.com/codesjoy/yggdrasil/v3/transport/support/security"
)

// ServerProvider returns the built-in http server transport provider.
func ServerProvider() remote.TransportServerProvider {
	return ServerProviderWithSettings(Settings{}, stats.NoOpHandler, nil, nil)
}

// ServerProviderWithSettings returns the built-in http server transport provider bound to explicit settings.
func ServerProviderWithSettings(
	settings Settings,
	statsHandler stats.Handler,
	builders map[string]marshaler.MarshalerBuilder,
	profiles map[string]security.Profile,
) remote.TransportServerProvider {
	return remote.NewTransportServerProvider(
		Protocol,
		func(handle remote.MethodHandle) (remote.Server, error) {
			opts := settings.Server
			if opts.Attr == nil {
				opts.Attr = map[string]string{}
			}
			if statsHandler == nil {
				statsHandler = stats.NoOpHandler
			}
			codec, err := newConfiguredMarshalersWithBuilders(builders, opts.Marshaler)
			if err != nil {
				return nil, err
			}
			s := &server{
				opts:         &opts,
				handle:       handle,
				statsHandler: statsHandler,
				emitStats:    !stats.IsNoOpHandler(statsHandler),
				codec:        codec,
			}
			material, err := buildSecurityMaterial(
				profiles,
				opts.SecurityProfile,
				"",
				security.SideServer,
			)
			if err != nil {
				return nil, err
			}
			s.securityMaterial = material
			s.securityMode = material.Mode
			s.requestAuth = material.RequestAuth
			s.httpSvr = &http.Server{
				Handler:      http.HandlerFunc(s.serveHTTP),
				ReadTimeout:  opts.ReadTimeout,
				WriteTimeout: opts.WriteTimeout,
				IdleTimeout:  opts.IdleTimeout,
			}
			return s, nil
		},
	)
}

type server struct {
	opts *ServerConfig

	mu            sync.Mutex
	lis           net.Listener
	httpSvr       *http.Server
	closed        bool
	address       string
	publishedAddr atomic.Pointer[serverAddress]

	handle remote.MethodHandle

	statsHandler     stats.Handler
	emitStats        bool
	codec            marshalerSet
	securityMaterial security.Material
	securityMode     security.Mode
	requestAuth      security.RequestAuthenticator
}

func (s *server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return http.ErrServerClosed
	}
	if s.lis != nil {
		return nil
	}
	lc := net.ListenConfig{}
	lis, err := lc.Listen(context.Background(), s.opts.Network, s.opts.Address)
	if err != nil {
		return err
	}
	lis, err = buildServerListener(lis, s.securityMaterial)
	if err != nil {
		_ = lis.Close()
		return err
	}
	s.lis = lis
	s.address = lis.Addr().String()
	s.publishedAddr.Store(&serverAddress{addr: lis.Addr(), text: s.address})
	return nil
}

func (s *server) Handle() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return http.ErrServerClosed
	}
	svr := s.httpSvr
	lis := s.lis
	s.mu.Unlock()
	if lis == nil {
		return net.ErrClosed
	}
	return svr.Serve(lis)
}

func (s *server) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	svr := s.httpSvr
	s.mu.Unlock()
	return svr.Shutdown(ctx)
}

func (s *server) Info() remote.ServerInfo {
	s.mu.Lock()
	addr := s.address
	s.mu.Unlock()
	return remote.ServerInfo{
		Protocol:   Protocol,
		Address:    addr,
		Attributes: s.opts.Attr,
	}
}

func (s *server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	method := r.URL.Path
	if method == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !strings.HasPrefix(method, "/") {
		method = "/" + method
	}

	emitStats := s.emitStats
	ctx := r.Context()
	ctx = metadata.WithInContext(
		ctx,
		transportmeta.ExtractMetadata(r.Header, MetadataHeaderPrefix),
	)
	if emitStats {
		ctx = s.statsHandler.TagRPC(ctx, &stats.RPCTagInfoBase{FullMethod: method})
	}
	ctx = metadata.WithStreamContext(ctx)
	localAddr := s.localAddr()
	authInfo, err := s.authenticateRequest(r)
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	ctx = transportmeta.AttachPeer(ctx, r, localAddr, authInfo)

	ssCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ss := &httpServerStream{
		ctx:                ssCtx,
		method:             method,
		req:                r,
		w:                  w,
		localAddr:          localAddr,
		maxBodyBytes:       localAddrOrZero(s.opts.MaxBodyBytes),
		statsHandler:       s.statsHandler,
		emitStats:          emitStats,
		beginTime:          time.Now(),
		remoteEndpoint:     r.RemoteAddr,
		localEndpoint:      s.localEndpoint(),
		configuredInbound:  s.codec.inbound,
		configuredOutbound: s.codec.outbound,
	}
	s.handle(ss)
}

func (s *server) authenticateRequest(r *http.Request) (security.AuthInfo, error) {
	if s.requestAuth == nil {
		return security.BasicAuthInfo{
			CommonAuthInfo: security.CommonAuthInfo{SecurityLevel: security.NoSecurity},
			Type:           string(security.ModeInsecure),
		}, nil
	}
	return s.requestAuth.AuthenticateRequest(r)
}

func addrString(a net.Addr) string {
	if a == nil {
		return ""
	}
	return a.String()
}

func localAddrOrZero(v int64) int64 {
	if v <= 0 {
		return 4 * 1024 * 1024
	}
	return v
}

type serverAddress struct {
	addr net.Addr
	text string
}

func (s *server) localAddr() net.Addr {
	if published := s.publishedAddr.Load(); published != nil {
		return published.addr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lis == nil {
		return nil
	}
	return s.lis.Addr()
}

func (s *server) localEndpoint() string {
	if published := s.publishedAddr.Load(); published != nil {
		return published.text
	}
	return addrString(s.localAddr())
}
