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

package helloworld

import (
	"reflect"
	"testing"

	"github.com/codesjoy/yggdrasil/v3/rpc/stream"
)

// Embedded stream methods remain in the generated concrete and public method sets.
var (
	_ GreeterServiceSayHelloStreamClient       = (*greeterserviceSayHelloStreamClient)(nil)
	_ GreeterServiceSayHelloClientStreamClient = (*greeterserviceSayHelloClientStreamClient)(nil)
	_ GreeterServiceSayHelloServerStreamClient = (*greeterserviceSayHelloServerStreamClient)(nil)
	_ GreeterServiceSayHelloStreamServer       = (*greeterserviceSayHelloStreamServer)(nil)
	_ GreeterServiceSayHelloClientStreamServer = (*greeterserviceSayHelloClientStreamServer)(nil)
	_ GreeterServiceSayHelloServerStreamServer = (*greeterserviceSayHelloServerStreamServer)(nil)
)

func TestGeneratedStreamsKeepEmbeddedMethods(t *testing.T) {
	for _, pair := range [][2]reflect.Type{
		{reflect.TypeFor[*greeterserviceSayHelloStreamClient](), reflect.TypeFor[stream.ClientStream]()},
		{reflect.TypeFor[*greeterserviceSayHelloClientStreamClient](), reflect.TypeFor[stream.ClientStream]()},
		{reflect.TypeFor[*greeterserviceSayHelloServerStreamClient](), reflect.TypeFor[stream.ClientStream]()},
		{reflect.TypeFor[*greeterserviceSayHelloStreamServer](), reflect.TypeFor[stream.ServerStream]()},
		{reflect.TypeFor[*greeterserviceSayHelloClientStreamServer](), reflect.TypeFor[stream.ServerStream]()},
		{reflect.TypeFor[*greeterserviceSayHelloServerStreamServer](), reflect.TypeFor[stream.ServerStream]()},
	} {
		for i := range pair[1].NumMethod() {
			name := pair[1].Method(i).Name
			if _, ok := pair[0].MethodByName(name); !ok {
				t.Errorf("%v lost method %s", pair[0], name)
			}
		}
	}
}
