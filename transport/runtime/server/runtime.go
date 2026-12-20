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

package server

import (
	"fmt"
	"slices"

	"github.com/codesjoy/yggdrasil/v3/rpc/interceptor"
	"github.com/codesjoy/yggdrasil/v3/transport/gateway/rest"
	"github.com/codesjoy/yggdrasil/v3/transport/support/marshaler"
	"github.com/codesjoy/yggdrasil/v3/transport/support/security"
)

func newServer(runtimeSnapshot Runtime) (Server, error) {
	cfg := runtimeSnapshot.ServerSettings()
	statsHandler := runtimeSnapshot.ServerStatsHandler()
	restCfg := runtimeSnapshot.RESTConfig()
	opts := []rest.Option{
		rest.WithMiddlewareProviders(runtimeSnapshot.RESTMiddlewareProviders()),
	}
	if strict, ok := runtimeSnapshot.(interface{ StrictRESTMiddlewares() bool }); ok &&
		strict.StrictRESTMiddlewares() {
		opts = append(opts, rest.WithStrictMiddlewareProviders())
	}
	s := &server{
		services:       map[string]*ServiceInfo{},
		servicesDesc:   map[string][]methodInfo{},
		restRouterDesc: []restRouterInfo{},
		stats:          statsHandler,
		runtime:        runtimeSnapshot,
	}
	if cfg.RestEnabled {
		s.restEnable = true
		var err error
		if profiles, ok := runtimeSnapshot.(interface {
			RESTSecurityProfiles() map[string]security.Profile
		}); ok {
			opts = append(opts, rest.WithSecurityProfiles(profiles.RESTSecurityProfiles()))
		}
		if restCfg != nil {
			supported := restCfg.Marshaler.Support
			if len(supported) == 0 {
				supported = []string{marshaler.SchemeJSONPb}
			}
			registry := marshaler.BuildMarshalerRegistryWithBuilders(
				runtimeSnapshot.MarshalerBuilders(),
				restCfg.Marshaler.Config.JSONPB,
				supported...,
			)
			opts = append(opts, rest.WithMarshalerRegistry(registry))
		}
		s.restSvr, err = rest.NewServer(restCfg, opts...)
		if err != nil {
			return nil, err
		}
	}
	if err := s.initInterceptor(); err != nil {
		return nil, err
	}
	if err := s.initRemoteServer(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *server) initInterceptor() error {
	cfg := s.runtime.ServerSettings()
	unaryNames := append([]string(nil), cfg.Interceptors.Unary...)
	unaryNames = dedupStableStrings(
		slices.DeleteFunc(unaryNames, func(v string) bool { return v == "" }),
	)
	streamNames := append([]string(nil), cfg.Interceptors.Stream...)
	streamNames = dedupStableStrings(
		slices.DeleteFunc(streamNames, func(v string) bool { return v == "" }),
	)
	var unary interceptor.UnaryServerInterceptor
	var streaming interceptor.StreamServerInterceptor
	var err error
	if strict, ok := s.runtime.(interface {
		BuildUnaryServerInterceptorE([]string) (interceptor.UnaryServerInterceptor, error)
		BuildStreamServerInterceptorE([]string) (interceptor.StreamServerInterceptor, error)
	}); ok {
		if len(unaryNames) > 0 {
			unary, err = strict.BuildUnaryServerInterceptorE(unaryNames)
			if err != nil {
				return err
			}
		}
		if len(streamNames) > 0 {
			streaming, err = strict.BuildStreamServerInterceptorE(streamNames)
			if err != nil {
				return err
			}
		}
	} else {
		if len(unaryNames) > 0 {
			unary = s.runtime.BuildUnaryServerInterceptor(unaryNames)
		}
		if len(streamNames) > 0 {
			streaming = s.runtime.BuildStreamServerInterceptor(streamNames)
		}
	}
	s.unaryInterceptor = unary
	s.streamInterceptor = streaming
	return nil
}

func (s *server) initRemoteServer() error {
	protocols := s.runtime.ServerSettings().Transports
	if len(protocols) == 0 {
		return nil
	}
	for _, protocol := range protocols {
		provider := s.runtime.TransportServerProvider(protocol)
		if provider == nil {
			return fmt.Errorf("server transport provider for protocol %s not found", protocol)
		}
		svr, err := provider.NewServer(s.handleStream)
		if err != nil {
			return fmt.Errorf("fault to new %s remote server: %v", protocol, err)
		}
		s.servers = append(s.servers, svr)
	}
	return nil
}

func dedupStableStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	seen := make(map[string]struct{}, len(values))
	i := 0
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		values[i] = value
		i++
	}
	return values[:i]
}
