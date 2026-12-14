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

package client

import (
	"context"
	"testing"

	"github.com/codesjoy/pkg/utils/xsync"
	remote "github.com/codesjoy/yggdrasil/v3/transport"
)

func BenchmarkClientInvoke(b *testing.B) {
	remoteClient := newMockRemoteClient("benchmark", remote.Ready)
	picker := newMockPicker()
	picker.AddResult(newMockPickResult(remoteClient), nil)
	cli := &client{ctx: context.Background(), fastFail: true, resolvedEvent: xsync.NewEvent()}
	cli.resolvedEvent.Fire()
	cli.pickerSnap.Store(&pickerSnap{picker: picker, blockingCh: make(chan struct{})})
	ctx := context.Background()
	var reply string
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := cli.Invoke(ctx, "/bench.Service/Call", "request", &reply); err != nil {
			b.Fatal(err)
		}
	}
}
