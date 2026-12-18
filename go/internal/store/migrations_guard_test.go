// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"database/sql"
	"io/fs"
	"log"
	"strings"
	"testing"
)

// The embedded migrations must be numbered 1..N with no gap and no duplicate: the runner skips anything <= the recorded version, so a late
// file with a low number would run on fresh installs and never on existing databases.
func TestMigrationFilesAreContiguousAndUnique(t *testing.T) {
	names, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]string{}
	max := 0
	for _, n := range names {
		v, err := migrationVersion(n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if prev, dup := seen[v]; dup {
			t.Errorf("version %d is used by both %s and %s", v, prev, n)
		}
		seen[v] = n
		if v > max {
			max = v
		}
	}
	// Numbers retired on purpose. A database that applied them keeps the row; a fresh install never sees the file. Add to this list only with the
	// reason (and the commit that removed the file), never to silence an accidental gap.
	retired := map[int]string{
		50: "0050_seed_infra_services.sql was deleted in 2b466e2 (duplicate seeded services); 0053_drop_seeded_infra_services.sql removes what it seeded",
	}
	for v := 1; v <= max; v++ {
		if _, ok := retired[v]; ok {
			if _, still := seen[v]; still {
				t.Errorf("version %d is listed as retired but a file exists for it: %s", v, seen[v])
			}
			continue
		}
		if _, ok := seen[v]; !ok {
			t.Errorf("no migration numbered %d (highest is %d): a gap means a number was skipped or a file renumbered", v, max)
		}
	}
}

// A migration older than the recorded version that was never applied is skipped by design, but never silently.
func TestMigrateWarnsAboutAnUnappliedOldMigration(t *testing.T) {
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Skipf("cannot open a raw sqlite handle here: %v", err)
	}
	raw.SetMaxOpenConns(1)
	defer raw.Close()
	if err := migrate(raw); err != nil {
		t.Fatalf("fresh migrate: %v", err)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(log.Writer())
	if err := migrate(raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "never applied") {
		t.Errorf("a fully applied database must not warn: %s", buf.String())
	}

	if _, err := raw.Exec(`DELETE FROM schema_migrations WHERE version = 46`); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := migrate(raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "0046_") || !strings.Contains(buf.String(), "never applied") {
		t.Errorf("a missing version 46 must be named in a warning, got: %q", buf.String())
	}
}
