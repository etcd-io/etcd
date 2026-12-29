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

package leasing

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	v3 "go.etcd.io/etcd/client/v3"
)

func TestLeaseEnd(t *testing.T) {
	const pfx = "0/"

	t.Run("WithFromKey end covers all leasing keys", func(t *testing.T) {
		require.Equal(t, v3.GetPrefixRangeEnd(pfx), leaseEnd(pfx, "\x00"))

		// The leasing range for Delete("a", WithFromKey()) must
		// include the leasing key for a user key after "a".
		lkey := pfx + "a"
		lend := leaseEnd(pfx, "\x00")
		leasingKey := pfx + "b"
		require.True(t, strings.Compare(leasingKey, lkey) >= 0)
		require.True(t, strings.Compare(leasingKey, lend) < 0)
	})

	t.Run("explicit end is prefixed unchanged", func(t *testing.T) {
		require.Equal(t, pfx+"z", leaseEnd(pfx, "z"))
	})

	t.Run("empty end is prefixed unchanged", func(t *testing.T) {
		require.Equal(t, pfx, leaseEnd(pfx, ""))
	})
}
