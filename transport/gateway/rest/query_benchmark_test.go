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

package rest

import (
	"context"
	"net/url"
	"testing"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

func BenchmarkQueryParameters(b *testing.B) {
	for _, test := range []struct {
		name   string
		values url.Values
	}{{"empty", nil}, {"scalar", url.Values{"value": {"example"}}}} {
		b.Run(test.name, func(b *testing.B) {
			msg := wrapperspb.String("")
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if err := PopulateQueryParametersContext(ctx, msg, test.values); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
