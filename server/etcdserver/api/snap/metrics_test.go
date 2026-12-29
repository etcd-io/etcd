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

package snap

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestV2SnapshotMetricsNotRegistered(t *testing.T) {
	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)

	var names []string
	for _, mf := range mfs {
		names = append(names, mf.GetName())
	}

	// Guards against the checks below passing because nothing was gathered.
	require.Contains(t, names, "etcd_snap_db_fsync_duration_seconds")
	require.NotContains(t, names, "etcd_debugging_snap_save_marshalling_duration_seconds")
	require.NotContains(t, names, "etcd_debugging_snap_save_total_duration_seconds")
	require.NotContains(t, names, "etcd_snap_fsync_duration_seconds")
}
