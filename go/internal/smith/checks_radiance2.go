// SPDX-License-Identifier: Apache-2.0

package smith

// checks_radiance2.go — radiance2_launch (docs/smith-radiance-coverage-plan.md, A2; ADR-0033).
//
// A Radiance 2.x engine takes its settings from one YAML file. The slot_launches row keeps the FLAG form on purpose (spec hash, launch-check and drift
// detection are defined over it); `forge slot-exec` converts it with radianceyaml.FromArgv at the moment of launch, writes
// <config dir>/<slot>.yaml (directory 0700, file 0600, temporary file plus rename) and execs `radiance --config <that file>`. So for an armed row of
// kind radiance2 the checkable facts are:
//
//   - the stored flags can still be converted (a row that cannot is a bad row: slot-exec would exit 78 and the unit would not restart);
//   - while the slot's unit is active, the file exists and is byte-for-byte what the conversion of the row gives (a hand edit, a stale file from
//     another row, or a failed write all show here), and neither the file nor its directory is group/world-writable;
//   - the engine executable exists, is a regular file and is not group/world-writable.
//
// The plugin directory (RADIANCE_HOME and libhalo*) of a 2.x build is already examined by radiance_host_prereqs, whose build listing includes the
// radiance2 kind, so it is not repeated here. Not checked, because ADR-0033 does not define it: the engine's own `--config FILE --check` verdict
// (running the engine from a sweep would start a GPU process; the deploy steps run it by hand). Pool members (slots s1..) are not in the collector's
// slot snapshot, so only the LLM slots a1..a4 get the content comparison; a radiance2 row on a pool slot still gets the conversion and executable checks.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jsaigou/the-forge/internal/enginekind"
	"github.com/jsaigou/the-forge/internal/radianceyaml"
	"github.com/jsaigou/the-forge/internal/slotexec"
	"github.com/jsaigou/the-forge/internal/store"
)

// slotConfigDir is where slot-exec writes the generated files.
func (e *CheckEnv) slotConfigDir() string {
	if e.SlotConfigDir != "" {
		return e.SlotConfigDir
	}
	return slotexec.DefaultConfigDir
}

// launchedCmdline is the command line the engine of row should be running with: the stored executable and flags, except for Radiance 2.x, where
// slot-exec replaces the flags with `--config <slot file>`.
func (e *CheckEnv) launchedCmdline(row store.SlotLaunch) []string {
	if row.EngineKind == enginekind.Radiance2 {
		return []string{row.Exe, "--config", filepath.Join(e.slotConfigDir(), row.Slot+".yaml")}
	}
	return append([]string{row.Exe}, row.Argv...)
}

func runRadiance2Launch(ctx context.Context, env *CheckEnv) Finding {
	const id = "radiance2_launch"
	armed, why := env.armedSlotLaunches(ctx)
	if why != "" {
		return skipFinding(id, why)
	}
	var rows []store.SlotLaunch
	for _, r := range armed {
		if r.EngineKind == enginekind.Radiance2 {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return skipFinding(id, "no armed launch row of a Radiance 2.x engine")
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Slot < rows[j].Slot })

	host := env.hostFS()
	read := env.ReadFile
	if read == nil {
		read = os.ReadFile
	}
	dir := env.slotConfigDir()
	var problems, unverified []string
	var compared int
	dirChecked := false
	for _, row := range rows {
		want, convErr := radianceyaml.FromArgv(row.Argv)
		if convErr != nil {
			problems = append(problems, fmt.Sprintf("slot %s: the stored flags of %q cannot be written as a 2.x settings file: %v", row.Slot, row.ConfigName, convErr))
		}
		// The executable.
		switch fi, err := host.Stat(row.Exe); {
		case errors.Is(err, fs.ErrNotExist):
			problems = append(problems, fmt.Sprintf("slot %s: the engine executable %s does not exist", row.Slot, row.Exe))
		case err != nil:
			unverified = append(unverified, fmt.Sprintf("%s (%v)", row.Exe, err))
		case !fi.Mode().IsRegular():
			problems = append(problems, fmt.Sprintf("slot %s: the engine executable %s is not a regular file", row.Slot, row.Exe))
		case groupWorldWritable(fi.Mode()):
			problems = append(problems, fmt.Sprintf("slot %s: the engine executable %s is group- or world-writable", row.Slot, row.Exe))
		}
		if convErr != nil || env.Snap == nil {
			continue
		}
		if _, active := activeSlot(env.Snap, row.Slot); !active {
			continue // the file is rewritten at every launch; an idle slot's copy says nothing
		}
		// The generated file of an active slot.
		path := filepath.Join(dir, row.Slot+".yaml")
		got, rerr := read(path)
		switch {
		case errors.Is(rerr, fs.ErrNotExist):
			problems = append(problems, fmt.Sprintf("slot %s is running but its settings file %s does not exist", row.Slot, path))
			continue
		case rerr != nil:
			unverified = append(unverified, fmt.Sprintf("%s (%v)", path, rerr))
			continue
		}
		compared++
		if string(got) != want {
			problems = append(problems, fmt.Sprintf("slot %s: %s differs from what its launch row produces (hand-edited, stale or half-written)", row.Slot, path))
		}
		if fi, serr := host.Stat(path); serr == nil && groupWorldWritable(fi.Mode()) {
			problems = append(problems, fmt.Sprintf("slot %s: %s is group- or world-writable", row.Slot, path))
		} else if serr != nil && !errors.Is(serr, fs.ErrNotExist) {
			unverified = append(unverified, fmt.Sprintf("%s (%v)", path, serr))
		}
		if !dirChecked {
			dirChecked = true
			if di, derr := host.Stat(dir); derr == nil && groupWorldWritable(di.Mode()) {
				problems = append(problems, fmt.Sprintf("the settings directory %s is group- or world-writable", dir))
			} else if derr != nil && !errors.Is(derr, fs.ErrNotExist) {
				unverified = append(unverified, fmt.Sprintf("%s (%v)", dir, derr))
			}
		}
	}
	sort.Strings(problems)
	sort.Strings(unverified)
	ev := map[string]any{"rows": len(rows), "files_compared": compared, "problems": problems, "cannot_verify": unverified, "config_dir": dir}
	if len(problems) > 0 {
		summary := "Radiance 2.x launch problem: " + problems[0]
		if len(problems) > 1 {
			summary += fmt.Sprintf(" (+%d more)", len(problems)-1)
		}
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: summary, SummaryKey: "checks.radiance2_launch.problem",
			Params: map[string]any{"first": problems[0], "more_count": len(problems) - 1}, Evidence: ev}
	}
	if len(unverified) > 0 {
		return Finding{CheckID: id, Severity: SeverityOK,
			Summary:    fmt.Sprintf("no Radiance 2.x launch problem found; %d item(s) could not be verified: %s", len(unverified), strings.Join(unverified, "; ")),
			SummaryKey: "checks.radiance2_launch.unverified", Params: map[string]any{"count": len(unverified), "items": strings.Join(unverified, "; ")}, Evidence: ev}
	}
	return Finding{CheckID: id, Severity: SeverityOK,
		Summary:    fmt.Sprintf("%d Radiance 2.x launch row(s) convert, their executables are sound and %d running slot(s) use exactly the settings file the row produces", len(rows), compared),
		SummaryKey: "checks.radiance2_launch.ok", Params: map[string]any{"rows": len(rows), "compared": compared}, Evidence: ev}
}
