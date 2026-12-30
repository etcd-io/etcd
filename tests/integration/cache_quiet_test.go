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

package integration

import (
	"testing"

	"github.com/stretchr/testify/require"

	"go.etcd.io/etcd/cache/v3"
	"go.etcd.io/etcd/tests/v3/framework/integration"
)

func TestCacheGetAfterOneWriteOutsidePrefix(t *testing.T) {
	if integration.ThroughProxy {
		t.Skip("grpc proxy currently does not support requesting progress notifications")
	}
	integration.BeforeTest(t)
	clus := integration.NewCluster(t, &integration.ClusterConfig{Size: 1})
	t.Cleanup(func() { clus.Terminate(t) })
	client := clus.Client(0)

	c, err := cache.New(client, "/foo")
	require.NoError(t, err)
	t.Cleanup(c.Close)
	require.NoError(t, c.WaitReady(t.Context()))

	_, err = client.Put(t.Context(), "/foo/a", "1")
	require.NoError(t, err)
	_, err = c.Get(t.Context(), "/foo/a")
	require.NoError(t, err)

	// Exactly one write outside the prefix.
	_, err = client.Put(t.Context(), "/bar", "1")
	require.NoError(t, err)
	_, err = c.Get(t.Context(), "/foo/a")
	require.NoError(t, err)
}
