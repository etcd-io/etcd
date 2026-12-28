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

package report

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func runPerfDashReport(t *testing.T, results []Result) []string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ARTIFACTS", dir)

	r := NewReport("%f", "put", true)
	go func() {
		for _, res := range results {
			r.Results() <- res
		}
		close(r.Results())
	}()
	<-r.Run()

	files, err := filepath.Glob(filepath.Join(dir, "EtcdAPI_benchmark_put_*.json"))
	require.NoError(t, err)
	return files
}

func TestPerfDashReport(t *testing.T) {
	start := time.Now()
	results := make([]Result, 100)
	for i := range results {
		results[i] = Result{Start: start, End: start.Add(10 * time.Millisecond)}
	}
	files := runPerfDashReport(t, results)
	require.Len(t, files, 1)

	b, err := os.ReadFile(files[0])
	require.NoError(t, err)
	var got perfdashFormattedReport
	require.NoError(t, json.Unmarshal(b, &got))
	require.Equal(t, "v1", got.Version)
	require.Len(t, got.DataItems, 1)
	require.Equal(t, "PUT", got.DataItems[0].Labels.Operation)
	require.Equal(t, "ms", got.DataItems[0].Unit)
	require.InDelta(t, 10, got.DataItems[0].Data.Perc50, 0.001)
}

// An all-failed run has no latencies. Writing a report would publish 0 ms
// percentiles that look like a performance improvement.
func TestPerfDashReportNotWrittenWithoutSuccessfulRequests(t *testing.T) {
	start := time.Now()
	files := runPerfDashReport(t, []Result{
		{Start: start, End: start.Add(time.Millisecond), Err: errors.New("oops")},
	})
	require.Empty(t, files)
}
