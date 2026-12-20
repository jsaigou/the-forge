// SPDX-License-Identifier: Apache-2.0

package smith

// checks_artifacts.go — radiance_artifacts and radiance_artifact_hash (docs/smith-radiance-coverage-plan.md, A3 and A6).
//
// A Radiance weight file (.rad) is a "container": revision 1 and revision 2 of the same model can have the SAME size (a defect fix rewrites a few
// hundred MiB of tensors in place), so size alone cannot tell a fixed file from an unfixed one. Only the hash can. Hashing a file of 90 GB or more
// reads all of it, which competes with inference for disk and page cache, so it is split:
//
//   - radiance_artifact_hash (ManualOnly) hashes every Radiance weight file that has no valid cached hash and stores the result;
//   - radiance_artifacts (scheduled) never reads file contents. It checks that each file exists and has the catalog's size, and compares the
//     cached hash (valid only while the file's size and modification time are unchanged) with the catalog's sha256 and with the operator's list of
//     superseded revisions (smith.artifact_revisions).
//
// "A newer, better revision exists" is the operator's knowledge, so it is operator data, like smith.binaries.tracked: set it with
// `forge config set smith.artifact_revisions '[{"sha256":"6b0887a7","status":"superseded","replacement_path":"...","note":"..."}]'`.
// The code never seeds it. Whether to switch production to the replacement is a separate decision and a separate quality check.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jsaigou/the-forge/internal/store"
)

const (
	// SettingArtifactRevisions is the operator-curated JSON array of ArtifactRevision.
	SettingArtifactRevisions = "smith.artifact_revisions"
	// SettingArtifactHashes is the hash cache radiance_artifact_hash writes (path → HashRecord). Written by Smith only, not by hand.
	SettingArtifactHashes = "smith.artifact_hashes"

	revisionMinHex   = 8 // a revision is named by at least this many hex characters of its sha256
	statusSuperseded = "superseded"
)

// ArtifactRevision is one smith.artifact_revisions entry: a file revision (named by the start of its sha256) the operator knows to be replaced.
type ArtifactRevision struct {
	SHA256          string `json:"sha256"`
	Status          string `json:"status"` // only "superseded" is acted on
	ReplacementPath string `json:"replacement_path"`
	Note            string `json:"note"`
}

// HashRecord is one cached hash. It is valid only while the file still has the same size and modification time.
type HashRecord struct {
	Size    int64 `json:"size"`
	ModNano int64 `json:"mod_nano"`
	// ChangeNano is the inode change time, which a copy that preserves the modification time (cp -p, rsync -t) cannot set. 0 in older records.
	ChangeNano int64  `json:"change_nano,omitempty"`
	SHA256     string `json:"sha256"`
	At         string `json:"at"`
}

// HashCache persists hashes between runs.
type HashCache interface {
	Load(ctx context.Context) (map[string]HashRecord, error)
	Save(ctx context.Context, m map[string]HashRecord) error
}

// weightPath is where a catalog weight file really is: a relative file_path is under the models directory, by the one rule the registry and the
// engine use (config.Paths.ResolveModelPath). Without a config the path is used as stored.
func (e *CheckEnv) weightPath(p string) string {
	if c := e.cfg(); c != nil {
		return c.Paths.ResolveModelPath(p)
	}
	return p
}

func normalizeHex(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// validRevisions keeps the entries that can be matched safely: a superseded status and a hex prefix of at least revisionMinHex characters.
func validRevisions(in []ArtifactRevision) []ArtifactRevision {
	var out []ArtifactRevision
	for _, r := range in {
		r.SHA256 = normalizeHex(r.SHA256)
		r.Status = strings.ToLower(strings.TrimSpace(r.Status))
		if r.Status == statusSuperseded && len(r.SHA256) >= revisionMinHex && isHex(r.SHA256) {
			out = append(out, r)
		}
	}
	return out
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// radianceWeight is one weight artifact served by at least one Radiance config.
type radianceWeight struct {
	Artifact store.Artifact
	Configs  []string
}

// radianceWeights lists the weight artifacts of every config on a Radiance engine kind, once each, in a stable order.
func radianceWeights(ctx context.Context, cat store.Catalog) ([]radianceWeight, error) {
	engines, err := cat.ListEngines(ctx)
	if err != nil {
		return nil, err
	}
	kindOf := map[int64]string{}
	for _, e := range engines {
		kindOf[e.ID] = e.Kind
	}
	cfgs, err := cat.ListConfigs(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[int64]*radianceWeight{}
	var order []int64
	for _, c := range cfgs {
		if !isRadianceKind(kindOf[c.EngineID], "") || c.WeightArtifactID == 0 {
			continue
		}
		w := byID[c.WeightArtifactID]
		if w == nil {
			a, err := cat.GetArtifact(ctx, c.WeightArtifactID)
			if err != nil {
				return nil, fmt.Errorf("artifact %d of config %q: %w", c.WeightArtifactID, c.Name, err)
			}
			w = &radianceWeight{Artifact: a}
			byID[c.WeightArtifactID] = w
			order = append(order, c.WeightArtifactID)
		}
		w.Configs = append(w.Configs, c.Name)
	}
	out := make([]radianceWeight, 0, len(order))
	for _, id := range order {
		w := byID[id]
		sort.Strings(w.Configs)
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Artifact.FilePath < out[j].Artifact.FilePath })
	return out, nil
}

// cachedHash returns the cached hash of a file when it is still valid for fi.
func cachedHash(cache map[string]HashRecord, path string, fi fs.FileInfo) (string, bool) {
	r, ok := cache[path]
	if !ok || r.Size != fi.Size() || r.ModNano != fi.ModTime().UnixNano() {
		return "", false
	}
	if now := changeNano(fi); r.ChangeNano != 0 && now != 0 && r.ChangeNano != now {
		return "", false
	}
	// The setting can be written by hand: callers compare against lower-case 64-digit hashes.
	sha := normalizeHex(r.SHA256)
	if len(sha) != 64 || !isHex(sha) {
		return "", false
	}
	return sha, true
}

func (e *CheckEnv) loadHashes(ctx context.Context) (map[string]HashRecord, error) {
	if e.HashCache == nil {
		return map[string]HashRecord{}, nil
	}
	m, err := e.HashCache.Load(ctx)
	if m == nil {
		m = map[string]HashRecord{}
	}
	return m, err
}

// evaluateRadianceArtifacts is the shared judgement: existence, size, then the cached hash against the catalog and the superseded list.
func evaluateRadianceArtifacts(ctx context.Context, env *CheckEnv, id string, extra map[string]any) Finding {
	if env.Catalog == nil {
		return skipFinding(id, "no catalog source")
	}
	weights, err := radianceWeights(ctx, env.Catalog)
	if err != nil {
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: fmt.Sprintf("could not read the catalog to find Radiance weight files: %v", err),
			SummaryKey: "checks.radiance_artifacts.catalog_error", Params: map[string]any{"error": err.Error()}}
	}
	if len(weights) == 0 {
		return skipFinding(id, "no Radiance config with a weight file")
	}
	cache, cacheErr := env.loadHashes(ctx)
	host := env.hostFS()
	revs := validRevisions(env.ArtifactRevisions)

	var problems, unverified, unhashed []string
	for _, w := range weights {
		a := w.Artifact
		path := env.weightPath(a.FilePath)
		label := fmt.Sprintf("%s (%s)", path, strings.Join(w.Configs, ", "))
		fi, err := host.Stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			problems = append(problems, fmt.Sprintf("%s does not exist", label))
			continue
		case err != nil:
			unverified = append(unverified, fmt.Sprintf("%s (%v)", label, err))
			continue
		}
		if a.FileSizeBytes > 0 && fi.Size() != a.FileSizeBytes {
			problems = append(problems, fmt.Sprintf("%s is %d bytes, the catalog says %d (partial or replaced file)", label, fi.Size(), a.FileSizeBytes))
		}
		sha, ok := cachedHash(cache, path, fi)
		if !ok {
			unhashed = append(unhashed, path)
			continue
		}
		if want := normalizeHex(a.SHA256); want != "" && want != sha {
			problems = append(problems, fmt.Sprintf("%s has sha256 %s, the catalog says %s", label, short(sha), short(want)))
		}
		for _, r := range revs {
			if strings.HasPrefix(sha, r.SHA256) {
				msg := fmt.Sprintf("%s serves superseded revision %s", label, short(sha))
				if r.ReplacementPath != "" {
					msg += "; replacement: " + r.ReplacementPath
				}
				if r.Note != "" {
					msg += " (" + r.Note + ")"
				}
				problems = append(problems, msg)
				break
			}
		}
	}
	if env.ArtifactRevisionsErr != nil {
		// An unreadable list is unknown, not empty: without it a superseded revision cannot be told from a current one.
		unverified = append(unverified, fmt.Sprintf("smith.artifact_revisions (could not be read: %v), so superseded revisions cannot be checked", env.ArtifactRevisionsErr))
	}
	sort.Strings(problems)
	sort.Strings(unverified)
	sort.Strings(unhashed)
	ev := map[string]any{"artifacts": len(weights), "problems": problems, "cannot_verify": unverified, "not_hashed": unhashed,
		"superseded_entries": len(revs)}
	if env.ArtifactRevisionsErr != nil {
		ev["revisions_read_error"] = env.ArtifactRevisionsErr.Error()
	}
	if cacheErr != nil {
		ev["hash_cache_error"] = cacheErr.Error()
	}
	for k, v := range extra {
		ev[k] = v
	}
	if len(problems) > 0 {
		summary := "Radiance weight file problem: " + problems[0]
		if len(problems) > 1 {
			summary += fmt.Sprintf(" (+%d more)", len(problems)-1)
		}
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: summary, SummaryKey: "checks.radiance_artifacts.problem",
			Params: map[string]any{"first": problems[0], "more_count": len(problems) - 1}, Evidence: ev}
	}
	if len(unverified) > 0 || cacheErr != nil {
		items := strings.Join(unverified, "; ")
		if cacheErr != nil {
			items = strings.TrimPrefix(items+"; hash cache unreadable: "+cacheErr.Error(), "; ")
		}
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: "Radiance weight files could not all be verified: " + items,
			SummaryKey: "checks.radiance_artifacts.unverified", Params: map[string]any{"items": items}, Evidence: ev}
	}
	if len(unhashed) > 0 {
		return Finding{CheckID: id, Severity: SeverityInfo,
			Summary:    fmt.Sprintf("%d Radiance weight file(s) exist with the catalog size; their revision is unknown until radiance_artifact_hash is run (it reads the whole file)", len(unhashed)),
			SummaryKey: "checks.radiance_artifacts.not_hashed", Params: map[string]any{"count": len(unhashed)}, Evidence: ev}
	}
	return Finding{CheckID: id, Severity: SeverityOK,
		Summary:    fmt.Sprintf("%d Radiance weight file(s) present, sized and hashed as the catalog says; none is a superseded revision", len(weights)),
		SummaryKey: "checks.radiance_artifacts.ok", Params: map[string]any{"count": len(weights)}, Evidence: ev}
}

func runRadianceArtifacts(ctx context.Context, env *CheckEnv) Finding {
	return evaluateRadianceArtifacts(ctx, env, "radiance_artifacts", nil)
}

// runRadianceArtifactHash hashes the files that have no valid cached hash, saving after each one so a long run keeps its progress, then judges.
func runRadianceArtifactHash(ctx context.Context, env *CheckEnv) Finding {
	const id = "radiance_artifact_hash"
	if env.Catalog == nil {
		return skipFinding(id, "no catalog source")
	}
	if env.HashCache == nil {
		return skipFinding(id, "no settings store to keep hashes in")
	}
	weights, err := radianceWeights(ctx, env.Catalog)
	if err != nil {
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: fmt.Sprintf("could not read the catalog to find Radiance weight files: %v", err),
			SummaryKey: "checks.radiance_artifacts.catalog_error", Params: map[string]any{"error": err.Error()}}
	}
	cache, err := env.loadHashes(ctx)
	if err != nil {
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: "hash cache unreadable: " + err.Error(),
			SummaryKey: "checks.radiance_artifacts.unverified", Params: map[string]any{"items": "hash cache unreadable: " + err.Error()}}
	}
	hash := env.HashFile
	if hash == nil {
		hash = hashFileSHA256
	}
	now := time.Now
	if env.Now != nil {
		now = env.Now
	}
	host := env.hostFS()
	var hashed, failed []string
	for _, w := range weights {
		p := env.weightPath(w.Artifact.FilePath)
		fi, err := host.Stat(p)
		if err != nil {
			continue // existence and size problems are the other check's finding; there is nothing to hash
		}
		if _, ok := cachedHash(cache, p, fi); ok {
			continue
		}
		sha, err := hash(ctx, p)
		if err != nil {
			if ctx.Err() != nil {
				return Finding{CheckID: id, Severity: SeverityWarn, Summary: "hashing was cancelled: " + ctx.Err().Error(),
					SummaryKey: "checks.radiance_artifacts.unverified", Params: map[string]any{"items": "hashing was cancelled"}}
			}
			failed = append(failed, fmt.Sprintf("%s (%v)", p, err))
			continue
		}
		// The file may have changed while it was read; only a file that still has the size and time it had before is recorded.
		after, serr := host.Stat(p)
		if serr != nil || after.Size() != fi.Size() || !after.ModTime().Equal(fi.ModTime()) {
			failed = append(failed, fmt.Sprintf("%s (changed while being hashed)", p))
			continue
		}
		rec := HashRecord{Size: fi.Size(), ModNano: fi.ModTime().UnixNano(), ChangeNano: changeNano(fi), SHA256: sha, At: now().UTC().Format(time.RFC3339)}
		cache[p] = rec
		// Hashing takes minutes: add this record to what is stored now, not to the copy loaded before it, or another run's hashes are lost.
		latest, err := env.HashCache.Load(ctx)
		if err == nil {
			latest[p] = rec
			err = env.HashCache.Save(ctx, latest)
		}
		if err != nil {
			return Finding{CheckID: id, Severity: SeverityWarn, Summary: "could not save the hash of " + p + ": " + err.Error(),
				SummaryKey: "checks.radiance_artifacts.unverified", Params: map[string]any{"items": "could not save a hash: " + err.Error()}}
		}
		hashed = append(hashed, p)
	}
	f := evaluateRadianceArtifacts(ctx, env, id, map[string]any{"hashed_now": hashed, "hash_failed": failed})
	return withHashFailures(f, failed)
}

// withHashFailures adds the files that could not be hashed to the finding, including what the translated text is built from.
func withHashFailures(f Finding, failed []string) Finding {
	if len(failed) == 0 {
		return f
	}
	list := strings.Join(failed, "; ")
	if f.Severity != SeverityWarn {
		f.Severity = SeverityWarn
		f.Summary = "Radiance weight files could not be hashed: " + list
		f.SummaryKey = "checks.radiance_artifacts.unverified"
		f.Params = map[string]any{"items": list}
		return f
	}
	f.Summary += "; could not be hashed: " + list
	if items, ok := f.Params["items"].(string); ok {
		f.Params["items"] = items + "; " + list
	}
	if more, ok := f.Params["more_count"].(int); ok {
		f.Params["more_count"] = more + len(failed)
	}
	return f
}

// hashFileSHA256 reads path once, sequentially, and returns its sha256 as hex. It gives the file's pages back to the kernel as it goes
// (dropFileCache) so reading a very large weight file does not push the running models' pages out, and stops promptly when ctx ends.
func hashFileSHA256(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 4<<20)
	var off, dropped int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			off += int64(n)
			if off-dropped >= 256<<20 {
				dropFileCache(f, dropped, off-dropped)
				dropped = off
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	dropFileCache(f, dropped, off-dropped)
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// artifactRevisionsRead reads smith.artifact_revisions and says whether the READ failed. Unset (not found, or empty) is a normal empty list with a nil
// error. A value that cannot be parsed is an error too, as is a real read failure: an unreadable list is unknown, not empty, so it is returned, because settingJSON folds "unset" and
// "could not read" into the same answer, and a transient settings error would then read as "no superseded revisions" and radiance_artifacts could
// say OK while a config serves a revision the operator marked superseded (review finding 1 of the second pass).
func (s *Smith) artifactRevisionsRead(ctx context.Context) ([]ArtifactRevision, error) {
	if s.d.Settings == nil {
		return []ArtifactRevision{}, nil
	}
	raw, err := s.d.Settings.Get(ctx, SettingArtifactRevisions)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return []ArtifactRevision{}, nil
		}
		return []ArtifactRevision{}, err
	}
	if len(raw) == 0 {
		return []ArtifactRevision{}, nil
	}
	var revs []ArtifactRevision
	if err := json.Unmarshal(raw, &revs); err != nil {
		return []ArtifactRevision{}, fmt.Errorf("%s is not a JSON array of revisions: %w", SettingArtifactRevisions, err)
	}
	return revs, nil
}

// ArtifactRevisions reads smith.artifact_revisions. Empty, never nil, when unset or malformed. A failure is logged here; the sweep itself uses
// artifactRevisionsRead so the failure reaches the finding as "cannot verify".
func (s *Smith) ArtifactRevisions(ctx context.Context) []ArtifactRevision {
	revs, err := s.artifactRevisionsRead(ctx)
	if err != nil {
		s.logf("smith.artifact_revisions could not be read: %v", err)
	}
	return revs
}

// settingsHashCache keeps the hash cache in the settings store.
type settingsHashCache struct{ s store.Settings }

func (c settingsHashCache) Load(ctx context.Context) (map[string]HashRecord, error) {
	raw, err := c.s.Get(ctx, SettingArtifactHashes)
	if errors.Is(err, store.ErrNotFound) || (err == nil && len(raw) == 0) {
		return map[string]HashRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]HashRecord{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s is not valid: %w", SettingArtifactHashes, err)
	}
	return m, nil
}

func (c settingsHashCache) Save(ctx context.Context, m map[string]HashRecord) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return c.s.Set(ctx, SettingArtifactHashes, raw)
}
