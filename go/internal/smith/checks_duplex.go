// SPDX-License-Identifier: Apache-2.0

package smith

// checks_duplex.go — duplex_readiness (docs/smith-radiance-coverage-plan.md, A5; ADR-0029).
//
// A speech-to-speech engine (function "duplex", today Haru 4B on Radiance) is an ON-DEMAND pool occupant: it is off most of the time and loads when a
// session asks. So this check never asks "is it running". It asks "if someone asked now, what would stop the load?", and an engine that is simply not
// loaded is healthy. For every enabled occupant that serves the duplex function it examines:
//
//   - the occupant is a catalog-config occupant whose named config exists in the catalog and runs on a Radiance engine kind;
//   - the config's build is not retired and its binary is a regular file nobody but the owner can write;
//   - the weight file (.rad) exists at the catalog size (the same resolution radiance_artifacts uses);
//   - no armed slot_launches row still names the config while the pool holds no running engine for it (the pool disarms a row when the unit is down,
//     so an armed row with nothing under it is a launch that never finished or a disarm that failed);
//   - the forge-duplex transport unit (smith.duplex.unit) is active, as the collector observed it.
//
// Not checked, by design: a lease with no engine under it. The pool already drops a lease whose engine instance is gone (specialist.leaseCountLocked),
// so that state is not observable from outside; and whether the memory budget would allow the load, which is the scheduler's fit gate's decision at load
// time. Names come from the host configuration and the catalog; nothing is hard-coded. The transport is judged by its systemd unit,
// not by a port: a unit name is one fact the operator already knows, and no port map or address is needed. Unset, or a unit the collector does not
// probe, is reported as "cannot verify" instead of a guess.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/jsaigou/the-forge/internal/collector"
	"github.com/jsaigou/the-forge/internal/enginekind"
	"github.com/jsaigou/the-forge/internal/store"
)

// catalogConfigKind is the occupant kind that hosts a catalog config (specialist.KindCatalogConfig; the literal avoids importing the pool into Smith).
const catalogConfigKind = "catalog-config"

// PoolMember is one specialist-pool slot as Smith needs to see it (the Deps seam PoolMembers; the daemon fills it from the pool's snapshot).
type PoolMember struct {
	Slot     string
	Occupant string
	State    string // empty | starting | running | failed | stopped | stopping
	Leases   int
}

func (e *CheckEnv) occupants(ctx context.Context) ([]store.Occupant, error) {
	if e.Occupants != nil {
		return e.Occupants(ctx)
	}
	if e.Store == nil {
		return nil, errors.New("no store")
	}
	return e.Store.Specialist().ListOccupants(ctx)
}

func runDuplexReadiness(ctx context.Context, env *CheckEnv) Finding {
	const id = "duplex_readiness"
	if env.Catalog == nil {
		return skipFinding(id, "no catalog source")
	}
	occs, err := env.occupants(ctx)
	if err != nil {
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: fmt.Sprintf("could not read the specialist pool's occupants: %v", err),
			SummaryKey: "checks.duplex_readiness.read_error", Params: map[string]any{"error": err.Error()}}
	}
	var duplex []store.Occupant
	for _, o := range occs {
		// An engine the operator switched off or stopped is a decision, not a fault: skipped silently, with no standing warning.
		if !o.Enabled || o.Stopped {
			continue
		}
		for _, fn := range o.Functions {
			if fn == store.FnDuplex {
				duplex = append(duplex, o)
				break
			}
		}
	}
	if len(duplex) == 0 {
		return skipFinding(id, "no enabled, running duplex engine in the specialist pool")
	}
	sort.Slice(duplex, func(i, j int) bool { return duplex[i].Name < duplex[j].Name })

	engines, err := env.Catalog.ListEngines(ctx)
	if err != nil {
		return duplexCatalogErr(id, err)
	}
	kindOf := map[int64]string{}
	for _, e := range engines {
		kindOf[e.ID] = e.Kind
	}
	configs, err := env.Catalog.ListConfigs(ctx)
	if err != nil {
		return duplexCatalogErr(id, err)
	}
	builds, err := env.Catalog.ListBuilds(ctx)
	if err != nil {
		return duplexCatalogErr(id, err)
	}
	buildByID := map[int64]store.Build{}
	for _, b := range builds {
		buildByID[b.ID] = b
	}
	cfgByName := map[string]store.Config{}
	for _, c := range configs {
		cfgByName[c.Name] = c
	}

	host := env.hostFS()
	// The pool is up only when the seam is wired AND returned a slice. The daemon wires the seam from the start and the closure returns nil until
	// the pool exists, then a non-nil (possibly empty) slice, so "wired" alone says nothing (review finding 28/31).
	var members []PoolMember
	havePool := false
	if env.PoolMembers != nil {
		if ms := env.PoolMembers(ctx); ms != nil {
			members, havePool = ms, true
		}
	}
	var rows []store.SlotLaunch
	var rowsWhy string
	if havePool {
		if r, why := env.armedSlotLaunches(ctx); why == "" {
			rows = r
		} else {
			rowsWhy = why
		}
	}

	var problems, unverified, names []string
	for _, o := range duplex {
		names = append(names, o.Name)
		if o.Kind != catalogConfigKind {
			problems = append(problems, fmt.Sprintf("%s: occupant kind %q cannot host a Radiance engine (it must be %s)", o.Name, o.Kind, catalogConfigKind))
			continue
		}
		cfgName := o.Params["config"]
		cfg, ok := cfgByName[cfgName]
		if cfgName == "" || !ok {
			problems = append(problems, fmt.Sprintf("%s: its catalog config %q does not exist", o.Name, cfgName))
			continue
		}
		if !enginekind.IsRadiance(kindOf[cfg.EngineID]) {
			problems = append(problems, fmt.Sprintf("%s: config %q runs on engine kind %q, not a Radiance engine", o.Name, cfgName, kindOf[cfg.EngineID]))
		}

		// The build.
		b, ok := buildByID[cfg.BuildID]
		switch {
		case cfg.BuildID == 0 || !ok:
			problems = append(problems, fmt.Sprintf("%s: config %q has no engine build", o.Name, cfgName))
		case b.Retired:
			problems = append(problems, fmt.Sprintf("%s: its build %q is retired", o.Name, b.Name))
		default:
			switch fi, err := host.Stat(b.BinaryPath); {
			case errors.Is(err, fs.ErrNotExist):
				problems = append(problems, fmt.Sprintf("%s: the binary %s of build %q does not exist", o.Name, b.BinaryPath, b.Name))
			case err != nil:
				unverified = append(unverified, fmt.Sprintf("%s (%v)", b.BinaryPath, err))
			case !fi.Mode().IsRegular():
				problems = append(problems, fmt.Sprintf("%s: the binary %s of build %q is not a regular file", o.Name, b.BinaryPath, b.Name))
			case groupWorldWritable(fi.Mode()):
				problems = append(problems, fmt.Sprintf("%s: the binary %s of build %q is group- or world-writable", o.Name, b.BinaryPath, b.Name))
			}
		}

		// The weight file.
		if cfg.WeightArtifactID == 0 {
			problems = append(problems, fmt.Sprintf("%s: config %q has no weight file", o.Name, cfgName))
		} else if a, err := env.Catalog.GetArtifact(ctx, cfg.WeightArtifactID); err != nil {
			unverified = append(unverified, fmt.Sprintf("weight artifact %d of %q (%v)", cfg.WeightArtifactID, cfgName, err))
		} else {
			p := env.weightPath(a.FilePath)
			switch fi, err := host.Stat(p); {
			case errors.Is(err, fs.ErrNotExist):
				problems = append(problems, fmt.Sprintf("%s: the weight file %s does not exist", o.Name, p))
			case err != nil:
				unverified = append(unverified, fmt.Sprintf("%s (%v)", p, err))
			case a.FileSizeBytes > 0 && fi.Size() != a.FileSizeBytes:
				problems = append(problems, fmt.Sprintf("%s: the weight file %s is %d bytes, the catalog says %d (partial or replaced file)", o.Name, p, fi.Size(), a.FileSizeBytes))
			}
		}

		// A launch row that outlived its engine.
		if havePool && rowsWhy == "" {
			for _, r := range rows {
				if r.ConfigName != cfgName {
					continue
				}
				running := false
				for _, m := range members {
					if m.Slot == r.Slot && m.Occupant == o.Name && (m.State == "running" || m.State == "starting" || m.State == "stopping") {
						running = true
					}
				}
				if !running {
					problems = append(problems, fmt.Sprintf("%s: slot %s still has an armed launch row (generation %d) for %q but the pool holds no engine for it there", o.Name, r.Slot, r.Generation, cfgName))
				}
			}
		}
	}
	if !havePool {
		unverified = append(unverified, "pool state (the specialist pool is not up yet)")
	} else if rowsWhy != "" && rowsWhy != noArmedRowsWhy {
		unverified = append(unverified, "armed launch rows ("+rowsWhy+")")
	}

	// The transport: the unit named by smith.duplex.unit, as the collector last observed it.
	unit := env.DuplexUnit
	switch {
	case unit == "":
		unverified = append(unverified, "the forge-duplex transport (smith.duplex.unit is not set)")
	case env.Snap == nil:
		unverified = append(unverified, "the forge-duplex transport (no collector snapshot yet)")
	default:
		st, probed := env.Snap.Units[unit]
		switch {
		case !probed:
			unverified = append(unverified, fmt.Sprintf("the forge-duplex transport (the collector has not probed unit %q yet; it picks smith.duplex.unit up on its next cycle)", unit))
		case unitNotFound(st):
			// systemd answered, but has no unit file for this name: the setting will never work until it is corrected.
			unverified = append(unverified, fmt.Sprintf("the forge-duplex transport (systemd has no unit %q; check smith.duplex.unit)", unit))
		case unitUnread(st):
			// The collector could not read the unit this cycle (the bus did not answer); this normally clears by itself.
			unverified = append(unverified, fmt.Sprintf("the forge-duplex transport (the collector could not read unit %q this cycle; it is retried every few seconds)", unit))
		case !st.Active():
			problems = append(problems, fmt.Sprintf("the forge-duplex transport (unit %s) is %s, so no session can start", unit, unitStateWord(st)))
		}
	}

	sort.Strings(problems)
	sort.Strings(unverified)
	ev := map[string]any{"engines": names, "problems": problems, "cannot_verify": unverified, "transport_unit": unit}
	if len(problems) > 0 {
		summary := "a duplex session could not start: " + problems[0]
		if len(problems) > 1 {
			summary += fmt.Sprintf(" (+%d more)", len(problems)-1)
		}
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: summary, SummaryKey: "checks.duplex_readiness.problem",
			Params: map[string]any{"first": problems[0], "more_count": len(problems) - 1}, Evidence: ev}
	}
	if len(unverified) > 0 {
		return Finding{CheckID: id, Severity: SeverityOK,
			Summary:    fmt.Sprintf("nothing found that would stop a duplex load; %d item(s) could not be verified: %s", len(unverified), strings.Join(unverified, "; ")),
			SummaryKey: "checks.duplex_readiness.unverified", Params: map[string]any{"count": len(unverified), "items": strings.Join(unverified, "; ")}, Evidence: ev}
	}
	return Finding{CheckID: id, Severity: SeverityOK,
		Summary:    fmt.Sprintf("%d duplex engine(s) (%s) could load on demand: config, build, weights and transport are in place", len(names), strings.Join(names, ", ")),
		SummaryKey: "checks.duplex_readiness.ok", Params: map[string]any{"count": len(names), "names": strings.Join(names, ", ")}, Evidence: ev}
}

func duplexCatalogErr(id string, err error) Finding {
	return Finding{CheckID: id, Severity: SeverityWarn, Summary: fmt.Sprintf("could not read the catalog to check the duplex engines: %v", err),
		SummaryKey: "checks.duplex_readiness.read_error", Params: map[string]any{"error": err.Error()}}
}

// unitNotFound reports whether systemd has no unit file for the name: it still answers, ActiveState "inactive", with LoadState "not-found". That is NOT
// true of every not-found unit: systemd also reports it for a unit whose file was deleted while its process kept running (ActiveState "active") and for
// a failed unit awaiting reset-failed (ActiveState "failed"); both are real states the check must still see, so only an inactive one counts.
func unitNotFound(st collector.UnitState) bool {
	return st.LoadState == "not-found" && st.ActiveState == "inactive"
}

// unitUnread reports whether st is the collector's placeholder for a failed read (engine.DBus.UnitStates writes a bare ActiveState "inactive" with no
// SubState when the property read fails). Anything systemd really reported about a unit that exists carries its own SubState.
func unitUnread(st collector.UnitState) bool {
	return st.ActiveState == "inactive" && st.SubState == "" && st.Result == "" && st.MainPID == 0 && st.LoadState == ""
}

// unitStateWord says what a unit is doing in plain words: its ActiveState, with the failure result when there is one.
func unitStateWord(st collector.UnitState) string {
	w := st.ActiveState
	if w == "" {
		w = "not running"
	}
	if st.Result != "" && st.Result != "success" {
		w += " (" + st.Result + ")"
	}
	return w
}
