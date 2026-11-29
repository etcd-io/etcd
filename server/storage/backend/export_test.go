// Copyright 2022 The etcd Authors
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

package backend

import (
	"github.com/prometheus/client_golang/prometheus/testutil"

	bolt "go.etcd.io/bbolt"
)

func DbFromBackendForTest(b Backend) *bolt.DB {
	return b.(*backend).db
}

func DefragLimitForTest() int {
	return defragLimit
}

func CommitsForTest(b Backend) int64 {
	return b.(*backend).Commits()
}

// IsDefragActiveForTest reports whether a Defrag() call is currently in progress.
func IsDefragActiveForTest() bool {
	return testutil.ToFloat64(isDefragActive) == 1
}

// WrapFsyncDirForTest replaces b's directory sync with f, which receives the
// directory and the original sync function.
func WrapFsyncDirForTest(b Backend, f func(dir string, fsync func(string) error) error) {
	be := b.(*backend)
	orig := be.fsyncDir
	be.fsyncDir = func(dir string) error { return f(dir, orig) }
}
