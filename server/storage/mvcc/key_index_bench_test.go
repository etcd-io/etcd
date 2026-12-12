// Copyright 2026 The etcd Authors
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

package mvcc

import (
	"fmt"
	"testing"

	"go.uber.org/zap"
)

func BenchmarkKeyIndexGet(b *testing.B) {
	for _, n := range []int{64, 4096} {
		b.Run(fmt.Sprintf("n=%d/latest", n), func(b *testing.B) {
			benchmarkKeyIndexGet(b, n, int64(n))
		})
		b.Run(fmt.Sprintf("n=%d/prev", n), func(b *testing.B) {
			benchmarkKeyIndexGet(b, n, int64(n-1))
		})
		b.Run(fmt.Sprintf("n=%d/oldest", n), func(b *testing.B) {
			benchmarkKeyIndexGet(b, n, 1)
		})
	}
}

func benchmarkKeyIndexGet(b *testing.B, n int, atRev int64) {
	lg := zap.NewNop()
	ki := &keyIndex{key: []byte("k")}
	for i := 1; i <= n; i++ {
		ki.put(lg, int64(i), 0)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, _, _, err := ki.get(lg, atRev); err != nil {
			b.Fatal(err)
		}
	}
}
