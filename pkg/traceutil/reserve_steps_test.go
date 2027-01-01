// Copyright 2027 The etcd Authors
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

package traceutil

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReserveSteps(t *testing.T) {
	tr := newTrace("test", nil)
	tr.Step("first")

	tr.ReserveSteps(10)

	require.Len(t, tr.steps, 1)
	require.GreaterOrEqual(t, cap(tr.steps), 11)
	require.Equal(t, "first", tr.steps[0].msg)

	tr.ReserveSteps(0)
	require.Len(t, tr.steps, 1)
}
