// SPDX-License-Identifier: Apache-2.0

package smith

// Brain-chain tests: the chain (smith.brain_chain) is a priority order — the
// highest-ranked loaded member answers, busy or not; nothing provisioned means
// single-model behavior. Loading by priority is in brain_priority_test.go.

import (
	"context"
	"testing"

	"github.com/jsaigou/the-forge/internal/sched"
)

// chainSched wraps sched.Stub with a configurable Status — the scheduler
// snapshot Brain()'s slot scan reads.
type chainSched struct {
	sched.Stub
	st sched.Status
}

func (c *chainSched) Status() sched.Status { return c.st }

func f64(v float64) *float64 { return &v }

func newChainSmith(t *testing.T, sch sched.Scheduler) *Smith {
	t.Helper()
	db := openDB(t)
	return New(Deps{Store: db, Settings: db.Settings(), Catalog: db.Catalog(), Sched: sch, Logf: t.Logf})
}

func TestBrainChain_HighestRankedLoadedMemberWinsEvenIfBusy(t *testing.T) {
	// ornith-35b ranks first and is busy; a lower member sits idle. Busy is not
	// a reason to step down: right after smith's own answer the brain it just
	// used is "busy" too.
	sch := &chainSched{st: sched.Status{
		Slots:       map[string]string{"a1": "ornith-35b", "a2": "gemma4-mtp"},
		IdleSeconds: map[string]*float64{"a1": f64(0), "a2": f64(400)},
	}}
	db := openDB(t)
	seedBrainCatalog(t, db)
	s := New(Deps{Store: db, Settings: db.Settings(), Catalog: db.Catalog(), Sched: sch, Logf: t.Logf})
	setSetting(t, db, SettingBrainChain, `["not-loaded","ornith-35b","gemma4-mtp"]`)

	br := s.Brain(context.Background())
	if br.Resolution != BrainLocalSlot || br.Model != "ornith-35b" || br.Slot != "a1" {
		t.Fatalf("Brain = %+v, want ornith-35b on a1", br)
	}
}

func TestBrainChain_NilWhenUnsetOrMalformed(t *testing.T) {
	s := newChainSmith(t, &chainSched{})
	ctx := context.Background()
	if got := s.BrainChain(ctx); got != nil {
		t.Errorf("unset = %v, want nil", got)
	}
	setSetting(t, s.d.Store, SettingBrainChain, `{not an array`)
	if got := s.BrainChain(ctx); got != nil {
		t.Errorf("malformed = %v, want nil (fail closed)", got)
	}
	setSetting(t, s.d.Store, SettingBrainChain, `["", "  "]`)
	if got := s.BrainChain(ctx); got != nil {
		t.Errorf("blank entries only = %v, want nil", got)
	}
}

func TestBrainChain_UnprovisionedBehaviorUnchanged(t *testing.T) {
	// No chain setting at all + smith.model resident on a slot → exactly the
	// pre-S5 resolution (the regression guard for the default path).
	sch := &chainSched{st: sched.Status{
		Slots:       map[string]string{"a1": "ornith-35b"},
		SlotLabels:  map[string]string{"a1": "A1"},
		IdleSeconds: map[string]*float64{"a1": f64(10)},
	}}
	db := openDB(t)
	seedBrainCatalog(t, db)
	s := New(Deps{Store: db, Settings: db.Settings(), Catalog: db.Catalog(), Sched: sch, Logf: t.Logf})
	setSetting(t, db, SettingModel, `"ornith-35b"`)

	br := s.Brain(context.Background())
	if br.Resolution != BrainLocalSlot || br.Model != "ornith-35b" || br.Slot != "a1" {
		t.Fatalf("Brain = %+v, want unchanged single-model resolution", br)
	}
}
