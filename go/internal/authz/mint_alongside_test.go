// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"context"
	"testing"
	"time"
)

// The old key must keep working until the caller has stored the new one and asks for the others to be revoked.
func TestMintAlongsideKeepsTheOldKeyUntilRevoked(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	expires := f.a.now().Add(time.Hour)
	old, err := f.a.MintScopedKey(ctx, "k", "", RoleOperator, "127.0.0.1", expires, ScopeSpeech)
	if err != nil {
		t.Fatal(err)
	}
	fresh, id, err := f.a.MintScopedKeyAlongside(ctx, "k", RoleOperator, "127.0.0.1", expires, ScopeSpeech)
	if err != nil {
		t.Fatal(err)
	}
	works := func(token string) bool {
		_, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", token, KindForge)
		return err == nil
	}
	if !works(old) || !works(fresh) {
		t.Fatal("both keys must work before the old one is revoked")
	}
	if err := f.a.RevokeOthersNamed(ctx, "k", id); err != nil {
		t.Fatal(err)
	}
	if works(old) || !works(fresh) {
		t.Fatal("only the new key must work afterwards")
	}
}
