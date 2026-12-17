// SPDX-License-Identifier: Apache-2.0

package router

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jsaigou/the-forge/internal/store"
)

// migratedTemplate runs every migration once per test binary and returns the resulting database file's bytes.
var migratedTemplate = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "router-testdb-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "template.db")
	db, err := store.Open(path)
	if err != nil {
		return nil, err
	}
	// Closing the last connection checkpoints the WAL, so the main file alone is complete.
	if err := db.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// openTestStore gives a test its own migrated database, copied from the template. Replaying the migrations for every
// test (openTestStore(t)) costs seconds each under -race, which pushed this package past CI's 20-minute timeout.
func openTestStore(t *testing.T) (*store.DB, error) {
	t.Helper()
	body, err := migratedTemplate()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(t.TempDir(), "test.db")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return nil, err
	}
	return store.Open(path)
}
