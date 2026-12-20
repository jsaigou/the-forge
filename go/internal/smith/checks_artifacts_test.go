// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/config"
	"github.com/jsaigou/the-forge/internal/store"
)

type artifactCatalog struct {
	fakeRadianceCatalog
	artifacts map[int64]store.Artifact
}

func (c artifactCatalog) GetArtifact(_ context.Context, id int64) (store.Artifact, error) {
	a, ok := c.artifacts[id]
	if !ok {
		return store.Artifact{}, store.ErrNotFound
	}
	return a, nil
}

type memCache struct {
	m        map[string]HashRecord
	loadErr  error
	saves    int
	saveFail error
}

func (c *memCache) Load(context.Context) (map[string]HashRecord, error) {
	if c.loadErr != nil {
		return nil, c.loadErr
	}
	out := map[string]HashRecord{}
	for k, v := range c.m {
		out[k] = v
	}
	return out, nil
}

func (c *memCache) Save(_ context.Context, m map[string]HashRecord) error {
	if c.saveFail != nil {
		return c.saveFail
	}
	c.saves++
	c.m = m
	return nil
}

const (
	rev1 = "6b0887a7aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rev2 = "27fadd11bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// radFile writes a weight file and returns a catalog serving it from one Radiance config.
func radFile(t *testing.T, size int, catSize int64, catSHA string) (artifactCatalog, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "w.rad")
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := artifactCatalog{
		fakeRadianceCatalog: fakeRadianceCatalog{
			engines: []store.Engine{{ID: 1, Kind: "llamacpp"}, {ID: 2, Kind: "radiance"}},
			configs: []store.Config{{ID: 81, Name: "flash-next", EngineID: 2, WeightArtifactID: 7}, {ID: 5, Name: "llama", EngineID: 1, WeightArtifactID: 8}},
		},
		artifacts: map[int64]store.Artifact{
			7: {ID: 7, FilePath: p, FileSizeBytes: catSize, SHA256: catSHA},
			8: {ID: 8, FilePath: "/nonexistent/llama.gguf"},
		},
	}
	return cat, p
}

func cacheFor(t *testing.T, p, sha string) *memCache {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return &memCache{m: map[string]HashRecord{p: {Size: fi.Size(), ModNano: fi.ModTime().UnixNano(), SHA256: sha}}}
}

func supersededRev1() []ArtifactRevision {
	return []ArtifactRevision{{SHA256: "6b0887a7", Status: "superseded", ReplacementPath: "/m/flash-size-q20fix.rad", Note: "Q2_0 scale fix"}}
}

func TestRadianceArtifacts_SupersededRevisionIsReported(t *testing.T) {
	cat, p := radFile(t, 100, 100, "")
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: cacheFor(t, p, rev1), ArtifactRevisions: supersededRev1()})
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "superseded revision 6b0887a7") || !strings.Contains(f.Summary, "flash-size-q20fix.rad") {
		t.Fatalf("want a warning naming the superseded revision and its replacement, got %v %q", f.Severity, f.Summary)
	}
	if !strings.Contains(f.Summary, "flash-next") {
		t.Errorf("the summary must name the config that serves it: %q", f.Summary)
	}
}

func TestRadianceArtifacts_CurrentRevisionIsOK(t *testing.T) {
	cat, p := radFile(t, 100, 100, rev2)
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: cacheFor(t, p, rev2), ArtifactRevisions: supersededRev1()})
	if f.Severity != SeverityOK {
		t.Fatalf("revision 2 must pass, got %v %q", f.Severity, f.Summary)
	}
}

func TestRadianceArtifacts_RelativeCatalogPathIsResolvedUnderModelsDir(t *testing.T) {
	cat, p := radFile(t, 100, 100, "")
	dir, base := filepath.Dir(p), filepath.Base(p)
	a := cat.artifacts[7]
	a.FilePath = base // the catalog stores it relative to the models directory
	cat.artifacts[7] = a
	cfg := &config.Config{}
	cfg.Paths.ModelsDir = dir
	env := &CheckEnv{Catalog: cat, Cfg: func() *config.Config { return cfg }, HashCache: cacheFor(t, p, rev1), ArtifactRevisions: supersededRev1()}
	f := runRadianceArtifacts(context.Background(), env)
	if f.Severity != SeverityWarn || strings.Contains(f.Summary, "does not exist") || !strings.Contains(f.Summary, "superseded revision") {
		t.Fatalf("a relative path must be found under the models directory: %v %q", f.Severity, f.Summary)
	}
	calls := 0
	env.HashCache, env.HashFile = &memCache{}, func(context.Context, string) (string, error) { calls++; return rev2, nil }
	if f := runRadianceArtifactHash(context.Background(), env); calls != 1 || f.Severity != SeverityOK {
		t.Fatalf("the hash check must read the resolved file: calls=%d %v %q", calls, f.Severity, f.Summary)
	}
}

func TestRadianceArtifacts_OnlyRadianceConfigsAreExamined(t *testing.T) {
	cat, p := radFile(t, 100, 100, "")
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: cacheFor(t, p, rev2)})
	if strings.Contains(f.Summary, "llama.gguf") {
		t.Fatalf("a llama.cpp config's file must not be examined: %q", f.Summary)
	}
}

func TestRadianceArtifacts_MissingAndWrongSize(t *testing.T) {
	cat, p := radFile(t, 100, 999, "")
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: cacheFor(t, p, rev2)})
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "100 bytes, the catalog says 999") {
		t.Fatalf("a size mismatch must warn: %v %q", f.Severity, f.Summary)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	f = runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: &memCache{}})
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "does not exist") {
		t.Fatalf("a missing file must warn: %v %q", f.Severity, f.Summary)
	}
}

func TestRadianceArtifacts_CatalogHashMismatch(t *testing.T) {
	cat, p := radFile(t, 100, 100, rev2)
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: cacheFor(t, p, rev1)})
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "the catalog says 27fadd11") {
		t.Fatalf("a hash differing from the catalog's must warn: %v %q", f.Severity, f.Summary)
	}
}

func TestRadianceArtifacts_StaleCacheIsNotTrusted(t *testing.T) {
	cat, p := radFile(t, 100, 100, "")
	c := cacheFor(t, p, rev1)
	// The file changes after it was hashed: the cached hash no longer says anything about it.
	if err := os.WriteFile(p, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: c, ArtifactRevisions: supersededRev1()})
	if f.Severity != SeverityInfo || !strings.Contains(f.Summary, "radiance_artifact_hash") {
		t.Fatalf("a changed file must read as not hashed, not as its old revision: %v %q", f.Severity, f.Summary)
	}
}

func TestRadianceArtifacts_ShortOrMalformedRevisionEntriesAreIgnored(t *testing.T) {
	cat, p := radFile(t, 100, 100, "")
	revs := []ArtifactRevision{{SHA256: "6b", Status: "superseded"}, {SHA256: "zzzzzzzz", Status: "superseded"}, {SHA256: "6b0887a7", Status: "current"}}
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: cacheFor(t, p, rev1), ArtifactRevisions: revs})
	if f.Severity != SeverityOK {
		t.Fatalf("an unusable entry must match nothing (a 2-character prefix would match everything): %v %q", f.Severity, f.Summary)
	}
}

func TestRadianceArtifacts_UnreadableCacheIsReportedNotSwallowed(t *testing.T) {
	cat, _ := radFile(t, 100, 100, "")
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat, HashCache: &memCache{loadErr: errors.New("bad json")}})
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "bad json") {
		t.Fatalf("a broken cache must be said: %v %q", f.Severity, f.Summary)
	}
}

func TestRadianceArtifacts_SkippedWithoutRadiance(t *testing.T) {
	cat := artifactCatalog{fakeRadianceCatalog: fakeRadianceCatalog{engines: []store.Engine{{ID: 1, Kind: "llamacpp"}}}}
	f := runRadianceArtifacts(context.Background(), &CheckEnv{Catalog: cat})
	if f.Severity == SeverityWarn || f.Severity == SeverityCrit {
		t.Fatalf("a host without Radiance gets no finding: %v %q", f.Severity, f.Summary)
	}
}

func TestRadianceArtifactHash_HashesOnceThenUsesTheCache(t *testing.T) {
	cat, p := radFile(t, 100, 100, "")
	cache := &memCache{}
	calls := 0
	env := &CheckEnv{Catalog: cat, HashCache: cache, ArtifactRevisions: supersededRev1(),
		HashFile: func(context.Context, string) (string, error) { calls++; return rev1, nil }}
	f := runRadianceArtifactHash(context.Background(), env)
	if calls != 1 || cache.saves != 1 {
		t.Fatalf("one file, one hash, one save: calls=%d saves=%d", calls, cache.saves)
	}
	if f.CheckID != "radiance_artifact_hash" || f.Severity != SeverityWarn || !strings.Contains(f.Summary, "superseded revision") {
		t.Fatalf("hashing must end by judging the revision: %v %q", f.Severity, f.Summary)
	}
	if rec := cache.m[p]; rec.SHA256 != rev1 || rec.Size != 100 {
		t.Fatalf("the hash is recorded with the file's size: %+v", rec)
	}
	runRadianceArtifactHash(context.Background(), env)
	if calls != 1 {
		t.Fatalf("a file whose hash is still valid is not read again: calls=%d", calls)
	}
}

func TestRadianceArtifactHash_FailureIsReported(t *testing.T) {
	cat, _ := radFile(t, 100, 100, "")
	env := &CheckEnv{Catalog: cat, HashCache: &memCache{},
		HashFile: func(context.Context, string) (string, error) { return "", errors.New("input/output error") }}
	f := runRadianceArtifactHash(context.Background(), env)
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "input/output error") {
		t.Fatalf("a read failure must be said: %v %q", f.Severity, f.Summary)
	}
}

func TestRadianceArtifactHash_FileChangedWhileHashingIsNotRecorded(t *testing.T) {
	cat, p := radFile(t, 100, 100, "")
	cache := &memCache{}
	env := &CheckEnv{Catalog: cat, HashCache: cache,
		HashFile: func(context.Context, string) (string, error) {
			later := time.Now().Add(time.Hour)
			return rev1, os.Chtimes(p, later, later)
		}}
	f := runRadianceArtifactHash(context.Background(), env)
	if len(cache.m) != 0 || f.Severity != SeverityWarn || !strings.Contains(f.Summary, "changed while being hashed") {
		t.Fatalf("a hash of a file that moved under the reader must not be kept: %+v %v %q", cache.m, f.Severity, f.Summary)
	}
}

func TestHashFileSHA256(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := hashFileSHA256(context.Background(), p)
	if err != nil || got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sha256(abc) = %q, %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hashFileSHA256(ctx, p); err == nil {
		t.Fatal("a cancelled context must stop the hash")
	}
}

func TestRadianceArtifactChecks_Registered(t *testing.T) {
	var scheduled, manual bool
	for _, c := range registry {
		switch c.ID {
		case "radiance_artifacts":
			scheduled = !c.ManualOnly && !c.Fast
		case "radiance_artifact_hash":
			manual = c.ManualOnly
		}
	}
	if !scheduled || !manual {
		t.Fatalf("radiance_artifacts must be scheduled (slow sweep) and radiance_artifact_hash manual-only: %v %v", scheduled, manual)
	}
}

// settingsFake is a settings store whose Get can fail: the sweep must tell "unset" from "could not read" (review finding 1, second pass).
type settingsFake struct {
	val []byte
	err error
}

func (f settingsFake) Get(context.Context, string) ([]byte, error) { return f.val, f.err }
func (settingsFake) Set(context.Context, string, []byte) error     { return nil }

func smithWithSettings(s store.Settings, logs *[]string) *Smith {
	return &Smith{d: Deps{Settings: s, Logf: func(f string, a ...any) { *logs = append(*logs, f) }}}
}

func TestArtifactRevisionsRead_UnsetMalformedAndFailed(t *testing.T) {
	ctx := context.Background()
	var logs []string

	// Unset, in both of the ways a store says it: nothing is wrong, nothing is logged.
	for _, f := range []settingsFake{{err: store.ErrNotFound}, {}} {
		revs, err := smithWithSettings(f, &logs).artifactRevisionsRead(ctx)
		if err != nil || revs == nil || len(revs) != 0 {
			t.Fatalf("an unset list is empty with no error: %v %v", revs, err)
		}
	}
	if len(logs) != 0 {
		t.Fatalf("unset is normal and silent: %v", logs)
	}
	// No settings store wired at all: empty, no error.
	if revs, err := smithWithSettings(nil, &logs).artifactRevisionsRead(ctx); err != nil || len(revs) != 0 {
		t.Fatalf("no store: %v %v", revs, err)
	}
	// Malformed: the list is unknown, not empty, so the check must be able to say "cannot verify"; the public reader logs it.
	revs, err := smithWithSettings(settingsFake{val: []byte(`{"not":"a list"}`)}, &logs).artifactRevisionsRead(ctx)
	if err == nil || len(revs) != 0 {
		t.Fatalf("a malformed value is an error: %v %v", revs, err)
	}
	if got := smithWithSettings(settingsFake{val: []byte(`{"not":"a list"}`)}, &logs).ArtifactRevisions(ctx); len(got) != 0 || len(logs) != 1 {
		t.Fatalf("the public reader logs it and returns nothing: %v %v", got, logs)
	}
	// A real read failure is returned, never folded into an empty list; the public reader logs it too.
	boom := errors.New("database is locked")
	revs, err = smithWithSettings(settingsFake{err: boom}, &logs).artifactRevisionsRead(ctx)
	if !errors.Is(err, boom) || len(revs) != 0 {
		t.Fatalf("a failed read must be reported: %v %v", revs, err)
	}
	logs = nil
	if got := smithWithSettings(settingsFake{err: boom}, &logs).ArtifactRevisions(ctx); len(got) != 0 || len(logs) != 1 {
		t.Fatalf("ArtifactRevisions logs a failed read: %v %v", got, logs)
	}
	// A readable list still comes through.
	revs, err = smithWithSettings(settingsFake{val: []byte(`[{"sha256":"6b0887a7","status":"superseded"}]`)}, &logs).artifactRevisionsRead(ctx)
	if err != nil || len(revs) != 1 || revs[0].SHA256 != "6b0887a7" {
		t.Fatalf("a good list is returned: %v %v", revs, err)
	}
}

// The case the finding describes: a config serves a revision the operator marked superseded, but the list could not be read. That must not read as OK.
func TestRadianceArtifacts_AnUnreadableRevisionListIsCannotVerifyNotOK(t *testing.T) {
	cat, p := radFile(t, 100, 100, "")
	env := &CheckEnv{Catalog: cat, HashCache: cacheFor(t, p, rev1)} // the file really is revision 1
	if f := runRadianceArtifacts(context.Background(), env); f.Severity != SeverityOK {
		t.Fatalf("with no list at all revision 1 is just a file: %s %q", f.Severity, f.Summary)
	}
	env.ArtifactRevisionsErr = errors.New("database is locked")
	f := runRadianceArtifacts(context.Background(), env)
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "smith.artifact_revisions") || !strings.Contains(f.Summary, "database is locked") {
		t.Fatalf("an unreadable list must say it cannot verify, not pass: %s %q", f.Severity, f.Summary)
	}
	if f.Evidence["revisions_read_error"] != "database is locked" {
		t.Errorf("the error belongs in the evidence: %v", f.Evidence)
	}
	// With the list readable and revision 1 marked superseded the real finding is unchanged.
	env.ArtifactRevisionsErr = nil
	env.ArtifactRevisions = supersededRev1()
	if f := runRadianceArtifacts(context.Background(), env); f.Severity != SeverityWarn || !strings.Contains(f.Summary, "superseded revision") {
		t.Fatalf("a readable list still finds the superseded revision: %s %q", f.Severity, f.Summary)
	}
}

func TestCachedHash_ChangedInodeAndHandWrittenRecords(t *testing.T) {
	_, p := radFile(t, 100, 100, "")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	rec := HashRecord{Size: fi.Size(), ModNano: fi.ModTime().UnixNano(), ChangeNano: changeNano(fi), SHA256: strings.ToUpper(rev1)}
	if got, ok := cachedHash(map[string]HashRecord{p: rec}, p, fi); !ok || got != rev1 {
		t.Fatalf("an upper-case record is normalised: %q %v", got, ok)
	}
	rec.ChangeNano++ // same size and modification time, but the inode changed since: cp -p over the file
	if _, ok := cachedHash(map[string]HashRecord{p: rec}, p, fi); ok {
		t.Fatal("a changed inode must be hashed again")
	}
	rec.ChangeNano, rec.SHA256 = 0, "abc"
	if _, ok := cachedHash(map[string]HashRecord{p: rec}, p, fi); ok {
		t.Fatal("a malformed hash is not a hash")
	}
}
