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

package snapshot

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRenameAndSyncDirSyncsAfterRename verifies that the parent directory is
// synced once the snapshot has been renamed into place, so the rename
// survives a crash. The sync must run after the rename, not before.
func TestRenameAndSyncDirSyncsAfterRename(t *testing.T) {
	dir := t.TempDir()
	partpath := filepath.Join(dir, "snapshot.db.part")
	dbPath := filepath.Join(dir, "snapshot.db")
	require.NoError(t, os.WriteFile(partpath, []byte("data"), 0o600))

	orig := syncDir
	defer func() { syncDir = orig }()
	var synced []string
	syncDir = func(d string) error {
		// At sync time the rename must already have happened.
		if _, err := os.Stat(partpath); !os.IsNotExist(err) {
			t.Errorf("directory synced before %q was renamed away", partpath)
		}
		if _, err := os.Stat(dbPath); err != nil {
			t.Errorf("directory synced before %q existed: %v", dbPath, err)
		}
		synced = append(synced, d)
		return orig(d)
	}

	require.NoError(t, renameAndSyncDir(partpath, dbPath))
	assert.Equal(t, []string{dir}, synced)
}

// TestRenameAndSyncDirRenameError verifies a failed rename reports the
// error and never syncs the directory.
func TestRenameAndSyncDirRenameError(t *testing.T) {
	orig := syncDir
	defer func() { syncDir = orig }()
	called := false
	syncDir = func(string) error { called = true; return nil }

	err := renameAndSyncDir(filepath.Join(t.TempDir(), "missing.part"), filepath.Join(t.TempDir(), "db"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "could not rename")
	assert.False(t, called)
}

// TestFsyncDir verifies syncing a directory and its error path.
func TestFsyncDir(t *testing.T) {
	require.NoError(t, fsyncDir(t.TempDir()))
	require.Error(t, fsyncDir(filepath.Join(t.TempDir(), "missing")))
}

// TestRenameAndSyncDirSyncError verifies a failed directory sync is
// reported instead of swallowed, so a rename that was never made durable
// is not reported as saved.
func TestRenameAndSyncDirSyncError(t *testing.T) {
	dir := t.TempDir()
	partpath := filepath.Join(dir, "snapshot.db.part")
	dbPath := filepath.Join(dir, "snapshot.db")
	require.NoError(t, os.WriteFile(partpath, []byte("data"), 0o600))

	orig := syncDir
	defer func() { syncDir = orig }()
	syncErr := errors.New("sync failed")
	syncDir = func(string) error { return syncErr }

	err := renameAndSyncDir(partpath, dbPath)
	require.Error(t, err)
	assert.ErrorIs(t, err, syncErr)
	assert.Contains(t, err.Error(), "could not fsync snapshot directory")
	// The rename itself already happened; only its durability is unconfirmed.
	if _, statErr := os.Stat(dbPath); statErr != nil {
		t.Errorf("expected %q to exist after rename, got: %v", dbPath, statErr)
	}
}
