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

package marshaler

import (
	"net/http"
	"testing"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

func BenchmarkJSONPbMarshal(b *testing.B) {
	j := NewJSONPbMarshalerWithConfig(nil)
	v := wrapperspb.String("benchmark")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := j.Marshal(v); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNormalizeContentType(b *testing.B) {
	for _, v := range []string{"application/json", "application/json; charset=utf-8", "application/json; broken"} {
		b.Run(v, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				NormalizeContentType(v)
			}
		})
	}
}

func BenchmarkGetMarshaler(b *testing.B) {
	mr := NewRegistry()
	if err := mr.Register("jsonpb", NewJSONPbMarshalerWithConfig(nil)); err != nil {
		b.Fatal(err)
	}
	r := &http.Request{
		Header: http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		mr.GetMarshaler(r)
	}
}
