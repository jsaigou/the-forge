// SPDX-License-Identifier: Apache-2.0

package authz

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/store"
)

// fakeHasher stands in for Argon2id in flow tests (the real KDF round-trip
// is covered by hasher_xcrypto_test.go). It counts verifies so the
// one-Argon2-verify-per-request contract point is testable.
type fakeHasher struct{ verifies atomic.Int64 }

func (f *fakeHasher) Hash(secret string) (string, error) { return "fake$" + secret, nil }

func (f *fakeHasher) Verify(encoded, secret string) (bool, error) {
	f.verifies.Add(1)
	if !strings.HasPrefix(encoded, "fake$") {
		return false, errBadHash
	}
	return encoded == "fake$"+secret, nil
}

type fixture struct {
	a      *Authorizer
	st     store.Store
	hasher *fakeHasher
	now    time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	f := &fixture{st: db, hasher: &fakeHasher{}, now: time.Unix(1_700_000_000, 0)}
	f.a = New(db,
		WithHasher(f.hasher),
		WithClock(func() time.Time { return f.now }),
	)
	return f
}

func (f *fixture) addUser(t *testing.T, username, password, role string) {
	t.Helper()
	if err := f.a.CreateUser(context.Background(), username, password, Role(role)); err != nil {
		t.Fatalf("CreateUser(%s): %v", username, err)
	}
}

func TestLoginAndSession(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addUser(t, "testuser", "hunter2hunter2", "admin")

	sess, id, err := f.a.Login(ctx, "testuser", "hunter2hunter2", "100.100.100.100", "test-ua")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if id.Name != "testuser" || id.Role != RoleAdmin || id.Kind != "" || id.KeyID != "" {
		t.Errorf("identity = %+v", id)
	}
	if len(sess.ID) < 40 || len(sess.CSRFToken) < 40 {
		t.Errorf("session id/csrf too short: %d/%d", len(sess.ID), len(sess.CSRFToken))
	}
	if !sess.ExpiresAt.Equal(f.now.Add(defaultSessionTTL)) {
		t.Errorf("expiry = %v", sess.ExpiresAt)
	}

	// Interface method resolves the cookie to the same identity.
	got, err := f.a.VerifySession(sess.ID)
	if err != nil || got.Name != "testuser" || !got.Role.Allows(RoleAdmin) {
		t.Fatalf("VerifySession: %+v err=%v", got, err)
	}

	// SessionInfo bootstraps the PWA: identity + CSRF token.
	_, csrf, err := f.a.SessionInfo(ctx, sess.ID)
	if err != nil || csrf != sess.CSRFToken {
		t.Fatalf("SessionInfo: csrf=%q err=%v", csrf, err)
	}

	// CSRF validation: exact token passes, anything else fails.
	if !f.a.ValidateCSRF(ctx, sess.ID, sess.CSRFToken) {
		t.Error("valid CSRF token rejected")
	}
	if f.a.ValidateCSRF(ctx, sess.ID, "wrong") || f.a.ValidateCSRF(ctx, sess.ID, "") {
		t.Error("invalid CSRF token accepted")
	}

	// Expiry: advancing past TTL invalidates and deletes the session.
	f.now = f.now.Add(defaultSessionTTL + time.Second)
	if _, err := f.a.VerifySession(sess.ID); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("expired session: got %v", err)
	}
	if _, err := f.st.Sessions().Get(ctx, sess.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("expired session should be deleted on verify")
	}
}

func TestLoginFailures(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addUser(t, "testuser", "hunter2hunter2", "admin")

	if _, _, err := f.a.Login(ctx, "testuser", "wrong-password", "ip1", ""); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("wrong password: %v", err)
	}
	if _, _, err := f.a.Login(ctx, "nobody", "hunter2hunter2", "ip1", ""); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("unknown user: %v", err)
	}
	if _, _, err := f.a.Login(ctx, "testuser", "", "ip1", ""); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("empty password: %v", err)
	}
	// Over-long password is rejected before the KDF (DoS guard).
	if _, _, err := f.a.Login(ctx, "testuser", strings.Repeat("x", 2000), "ip1", ""); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("oversized password: %v", err)
	}
}

func TestLoginRateLimit(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addUser(t, "testuser", "hunter2hunter2", "admin")

	for i := 0; i < 10; i++ {
		if _, _, err := f.a.Login(ctx, "testuser", "wrong", "attacker-ip", ""); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	// 11th attempt — even with the RIGHT password — is rate limited.
	if _, _, err := f.a.Login(ctx, "testuser", "hunter2hunter2", "attacker-ip", ""); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("11th attempt: got %v, want ErrRateLimited", err)
	}
	// A different IP is unaffected.
	if _, _, err := f.a.Login(ctx, "testuser", "hunter2hunter2", "other-ip", ""); err != nil {
		t.Fatalf("other IP: %v", err)
	}
	// Window expiry unblocks.
	f.now = f.now.Add(61 * time.Second)
	if _, _, err := f.a.Login(ctx, "testuser", "hunter2hunter2", "attacker-ip", ""); err != nil {
		t.Fatalf("after window: %v", err)
	}
}

func TestDisabledUser(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addUser(t, "testuser", "hunter2hunter2", "admin")
	f.addUser(t, "bob", "hunter2hunter2", "viewer")

	sess, _, err := f.a.Login(ctx, "bob", "hunter2hunter2", "ip", "")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	// Disable bob directly in the store (no Update in the frozen interface;
	// recreate with disabled set).
	u, _ := f.st.Users().ByUsername(ctx, "bob")
	if err := f.st.Users().Delete(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Users().Create(ctx, store.User{
		Username: "bob", PasswordHash: u.PasswordHash, Role: u.Role, Disabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := f.a.Login(ctx, "bob", "hunter2hunter2", "ip", ""); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("disabled login: %v", err)
	}
	// The old session died with the FK cascade; a surviving session for a
	// disabled user would also be rejected by the userByID disabled check.
	if _, err := f.a.VerifySession(sess.ID); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("disabled session: %v", err)
	}
}

func TestBearerKeys(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	token, err := f.a.MintKey(ctx, KindForge, "opencode", "", RoleOperator, "", time.Time{})
	if err != nil {
		t.Fatalf("MintKey: %v", err)
	}
	kind, keyid, _, err := ParseToken(token)
	if err != nil || kind != KindForge {
		t.Fatalf("minted token fails frozen grammar: %v (kind=%s)", err, kind)
	}

	f.hasher.verifies.Store(0)
	id, err := f.a.VerifyBearer(token, KindForge)
	if err != nil {
		t.Fatalf("VerifyBearer: %v", err)
	}
	if id.Name != "opencode" || id.Role != RoleOperator || id.KeyID != keyid || id.Kind != KindForge {
		t.Errorf("identity = %+v", id)
	}
	// Exactly one hash verify per request (keyid routes to one row).
	if n := f.hasher.verifies.Load(); n != 1 {
		t.Errorf("verifies = %d, want exactly 1", n)
	}

	// Kind enforcement: a forge token must not pass as router.
	if _, err := f.a.VerifyBearer(token, KindRouter); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("cross-kind: %v", err)
	}
	// Wrong secret, valid keyid.
	forged := FormatToken(KindForge, keyid, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if _, err := f.a.VerifyBearer(forged, KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("forged secret: %v", err)
	}
	// Garbage token.
	if _, err := f.a.VerifyBearer("not-a-token", KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("garbage: %v", err)
	}

	// Router keys carry no role.
	routerToken, err := f.a.MintKey(ctx, KindRouter, "agent-x", "", "", "", time.Time{})
	if err != nil {
		t.Fatalf("MintKey router: %v", err)
	}
	routerID, err := f.a.VerifyBearer(routerToken, KindRouter)
	if err != nil || routerID.Role != "" || routerID.Name != "agent-x" {
		t.Fatalf("router identity = %+v err=%v", routerID, err)
	}
	if routerID.Role.Allows(RoleViewer) {
		t.Error("role-less identity must not pass any RBAC check")
	}
	if _, err := f.a.MintKey(ctx, KindRouter, "agent-x", "", RoleAdmin, "", time.Time{}); err == nil {
		t.Error("router key with role must be rejected")
	}
	if _, err := f.a.MintKey(ctx, KindForge, "x", "", "superuser", "", time.Time{}); err == nil {
		t.Error("invalid role must be rejected")
	}

	// Re-minting the same name revokes the old key.
	token2, err := f.a.MintKey(ctx, KindForge, "opencode", "", RoleViewer, "", time.Time{})
	if err != nil {
		t.Fatalf("re-mint: %v", err)
	}
	if _, err := f.a.VerifyBearer(token, KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Error("old key must be revoked after re-mint")
	}
	if _, err := f.a.VerifyBearer(token2, KindForge); err != nil {
		t.Errorf("new key must verify: %v", err)
	}

	// Explicit revoke.
	_, keyid2, _, _ := ParseToken(token2)
	if err := f.a.RevokeKey(ctx, keyid2); err != nil {
		t.Fatalf("RevokeKey: %v", err)
	}
	if _, err := f.a.VerifyBearer(token2, KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Error("revoked key must not verify")
	}
}

func TestBearerRateLimit(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token, err := f.a.MintKey(ctx, KindRouter, "libre", "", "", "", time.Time{})
	if err != nil {
		t.Fatal(err)
	}

	bad := FormatToken(KindRouter, "000000000000", "aaaaaaaaaaaaaaaaaaaaaaaa")
	for i := 0; i < 10; i++ {
		if _, err := f.a.VerifyBearerFrom(ctx, "ip9", bad, KindRouter); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, err := f.a.VerifyBearerFrom(ctx, "ip9", token, KindRouter); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("limited: got %v", err)
	}
	if _, err := f.a.VerifyBearerFrom(ctx, "ip-clean", token, KindRouter); err != nil {
		t.Fatalf("clean IP: %v", err)
	}
}

// TestMintKeyBoundIP covers #34: a key minted with a non-empty boundIP only
// verifies from that exact IP — both via VerifyBearerFrom (production path)
// and VerifyBearer (test-only, ip="").
func TestMintKeyBoundIP(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token, err := f.a.MintKey(ctx, KindForge, "laptop-cli", "", RoleOperator, "100.100.100.100", time.Time{})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.a.VerifyBearerFrom(ctx, "100.100.100.100", token, KindForge); err != nil {
		t.Fatalf("bound IP should verify: %v", err)
	}
	if _, err := f.a.VerifyBearerFrom(ctx, "203.0.113.9", token, KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("different IP must not verify, got %v", err)
	}
	if _, err := f.a.VerifyBearer(token, KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("VerifyBearer (ip=\"\") must not verify a bound key, got %v", err)
	}
}

// TestMintKeyUnboundVerifiesFromAnyIP covers the router/MCP default (#34):
// boundIP="" must keep verifying from any IP, unchanged from pre-#34
// behavior.
func TestMintKeyUnboundVerifiesFromAnyIP(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token, err := f.a.MintKey(ctx, KindRouter, "opencode", "", "", "", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"100.100.100.100", "203.0.113.9", "ip-anything"} {
		if _, err := f.a.VerifyBearerFrom(ctx, ip, token, KindRouter); err != nil {
			t.Errorf("unbound key from %s: %v", ip, err)
		}
	}
}

// TestMintKeyExpiry covers #36: a key minted with a non-zero expiresAt
// verifies until that instant, then fails — never expiring for a zero
// expiresAt is exercised implicitly by every other MintKey test in this file.
func TestMintKeyExpiry(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token, err := f.a.MintKey(ctx, KindForge, "cli", "", RoleOperator, "", f.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.VerifyBearer(token, KindForge); err != nil {
		t.Fatalf("not yet expired: %v", err)
	}

	// Exactly at expiry: not-before semantics (a.now().Before(ExpiresAt))
	// treat the boundary instant itself as expired.
	f.now = f.now.Add(time.Hour)
	if _, err := f.a.VerifyBearer(token, KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("at expiry instant, want ErrUnauthenticated, got %v", err)
	}

	f.now = f.now.Add(time.Minute)
	if _, err := f.a.VerifyBearer(token, KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("past expiry, want ErrUnauthenticated, got %v", err)
	}
}

func TestTouchThrottling(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	token, err := f.a.MintKey(ctx, KindForge, "k", "", RoleViewer, "", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	_, keyid, _, _ := ParseToken(token)

	// First verify touches last_used_at.
	if _, err := f.a.VerifyBearer(token, KindForge); err != nil {
		t.Fatal(err)
	}
	k, _ := f.st.Keys().Get(ctx, keyid)
	first := k.LastUsedAt
	if first.IsZero() {
		t.Fatal("first verify should touch last_used_at")
	}

	// Verifies within the throttle window do not write.
	f.now = f.now.Add(10 * time.Second)
	if _, err := f.a.VerifyBearer(token, KindForge); err != nil {
		t.Fatal(err)
	}
	k, _ = f.st.Keys().Get(ctx, keyid)
	if !k.LastUsedAt.Equal(first) {
		t.Error("touch inside the throttle window should be skipped")
	}

	// After the window, the touch lands.
	f.now = f.now.Add(defaultTouchEvery)
	if _, err := f.a.VerifyBearer(token, KindForge); err != nil {
		t.Fatal(err)
	}
	k, _ = f.st.Keys().Get(ctx, keyid)
	if k.LastUsedAt.Equal(first) {
		t.Error("touch after the throttle window should be recorded")
	}
}

func TestFirstRunWizard(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	required, err := f.a.SetupRequired(ctx)
	if err != nil || !required {
		t.Fatalf("fresh DB: required=%v err=%v", required, err)
	}

	if err := f.a.CompleteSetup(ctx, "testuser", "short"); err == nil {
		t.Error("short password must be rejected")
	}
	if err := f.a.CompleteSetup(ctx, "testuser", "a-real-password"); err != nil {
		t.Fatalf("CompleteSetup: %v", err)
	}

	required, _ = f.a.SetupRequired(ctx)
	if required {
		t.Error("setup must not be required after completion")
	}
	if err := f.a.CompleteSetup(ctx, "eve", "another-password"); err == nil {
		t.Error("second setup must be refused")
	}

	v, err := f.st.Settings().Get(ctx, "wizard.completed")
	if err != nil || string(v) != "true" {
		t.Errorf("wizard.completed = %q err=%v", v, err)
	}

	// The wizard-created account is a working admin.
	_, id, err := f.a.Login(ctx, "testuser", "a-real-password", "ip", "")
	if err != nil || id.Role != RoleAdmin {
		t.Fatalf("wizard admin login: %+v err=%v", id, err)
	}
}

// TestNoSecretsInErrors: every error path that involves a secret must not
// echo it back.
func TestNoSecretsInErrors(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addUser(t, "testuser", "sup3r-secret-pw", "admin")

	_, _, err := f.a.Login(ctx, "testuser", "sup3r-secret-pw-typo", "ip", "")
	if err != nil && strings.Contains(err.Error(), "sup3r-secret") {
		t.Error("login error leaks the password")
	}

	token, _ := f.a.MintKey(ctx, KindForge, "k", "", RoleViewer, "", time.Time{})
	_, _, secret, _ := ParseToken(token)
	_, err = f.a.VerifyBearer(token, KindRouter)
	if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), token)) {
		t.Error("bearer error leaks the token")
	}
}

// ADR-0020 F11: the rules for a scoped key are enforced where it is minted, whichever surface asks, and the scope comes
// back on the verified identity.
// The speech-setup scope is short-lived like the catalog one, and the store accepts it (its column has a CHECK constraint).
func TestMintScopedKey_SpeechSetup(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.a.MintScopedKey(ctx, "setup", "", RoleAdmin, "", f.now.Add(MaxScopedKeyTTL+time.Hour), ScopeSpeechSetup); err == nil {
		t.Error("a speech-setup key may live at most a day")
	}
	token, err := f.a.MintScopedKey(ctx, "setup", "", RoleAdmin, "", f.now.Add(10*time.Minute), ScopeSpeechSetup)
	if err != nil {
		t.Fatal(err)
	}
	id, err := f.a.VerifyBearer(token, KindForge)
	if err != nil || id.Scope != ScopeSpeechSetup || id.Role != RoleAdmin {
		t.Fatalf("identity: %+v %v", id, err)
	}
}

func TestMintScopedKeyRulesAndIdentity(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	soon := f.now.Add(time.Hour)

	bad := map[string]func() error{
		"no scope":      func() error { _, e := f.a.MintScopedKey(ctx, "a", "", RoleAdmin, "", soon, ""); return e },
		"unknown scope": func() error { _, e := f.a.MintScopedKey(ctx, "a", "", RoleAdmin, "", soon, "everything"); return e },
		"never expires": func() error {
			_, e := f.a.MintScopedKey(ctx, "a", "", RoleAdmin, "", time.Time{}, ScopeCatalog)
			return e
		},
		"over a day": func() error {
			_, e := f.a.MintScopedKey(ctx, "a", "", RoleAdmin, "", f.now.Add(25*time.Hour), ScopeCatalog)
			return e
		},
		"no valid role": func() error { _, e := f.a.MintScopedKey(ctx, "a", "", "superuser", "", soon, ScopeCatalog); return e },
		"router + scope": func() error {
			_, e := f.a.mintKey(ctx, KindRouter, "a", "", "", "", soon, ScopeCatalog, true)
			return e
		},
	}
	for name, fn := range bad {
		if fn() == nil {
			t.Errorf("%s: mint accepted it", name)
		}
	}
	token, err := f.a.MintScopedKey(ctx, "agent", "", RoleAdmin, "", f.now.Add(MaxScopedKeyTTL), ScopeCatalog)
	if err != nil {
		t.Fatalf("a scoped key at exactly the cap: %v", err)
	}
	ident, err := f.a.VerifyBearer(token, KindForge)
	if err != nil || ident.Scope != ScopeCatalog || ident.Role != RoleAdmin {
		t.Fatalf("identity = %+v err=%v, want admin scoped to catalog", ident, err)
	}
	plain, _ := f.a.MintKey(ctx, KindForge, "plain", "", RoleAdmin, "", time.Time{})
	if pi, err := f.a.VerifyBearer(plain, KindForge); err != nil || pi.Scope != "" {
		t.Errorf("an ordinary key carries scope %q (err %v)", pi.Scope, err)
	}
}

// The duplex scope (ADR-0029) follows the speech scope: a service that runs continuously, so a year, expiring, bound to loopback.
func TestMintDuplexScopedKeyRules(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	year := f.now.Add(MaxDuplexKeyTTL)
	bad := map[string]func() error{
		"unbound": func() error { _, e := f.a.MintScopedKey(ctx, "dx", "", RoleOperator, "", year, ScopeDuplex); return e },
		"tailnet bound": func() error {
			_, e := f.a.MintScopedKey(ctx, "dx", "", RoleOperator, "100.64.0.9", year, ScopeDuplex)
			return e
		},
		"never expires": func() error {
			_, e := f.a.MintScopedKey(ctx, "dx", "", RoleOperator, "127.0.0.1", time.Time{}, ScopeDuplex)
			return e
		},
		"over a year": func() error {
			_, e := f.a.MintScopedKey(ctx, "dx", "", RoleOperator, "127.0.0.1", f.now.Add(MaxDuplexKeyTTL+time.Hour), ScopeDuplex)
			return e
		},
	}
	for name, fn := range bad {
		if fn() == nil {
			t.Errorf("%s: mint accepted it", name)
		}
	}
	token, err := f.a.MintScopedKey(ctx, "forge-duplex", "", RoleOperator, "127.0.0.1", year, ScopeDuplex)
	if err != nil {
		t.Fatalf("a loopback-bound duplex key at the cap: %v", err)
	}
	if ident, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", token, KindForge); err != nil || ident.Scope != ScopeDuplex || ident.Role != RoleOperator {
		t.Fatalf("identity = %+v err=%v, want operator scoped to %q", ident, err, ScopeDuplex)
	}
	// The binding keeps the key on the host: the same key from a tailnet address is refused.
	if _, err := f.a.VerifyBearerFrom(ctx, "100.64.0.9", token, KindForge); err == nil {
		t.Error("a loopback-bound duplex key was accepted from a tailnet address")
	}
}

// The speech scope is for a service that must run continuously: it may live a year (the catalog scope stays at a day), but it must expire and it
// must be bound to a loopback address so only a caller on the host can use it.
func TestMintSpeechScopedKeyRules(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	year := f.now.Add(MaxSpeechKeyTTL)

	bad := map[string]func() error{
		"unbound": func() error { _, e := f.a.MintScopedKey(ctx, "tts", "", RoleOperator, "", year, ScopeSpeech); return e },
		"bound to a tailnet ip": func() error {
			_, e := f.a.MintScopedKey(ctx, "tts", "", RoleOperator, "100.64.0.9", year, ScopeSpeech)
			return e
		},
		"bound to garbage": func() error {
			_, e := f.a.MintScopedKey(ctx, "tts", "", RoleOperator, "localhost", year, ScopeSpeech)
			return e
		},
		"never expires": func() error {
			_, e := f.a.MintScopedKey(ctx, "tts", "", RoleOperator, "127.0.0.1", time.Time{}, ScopeSpeech)
			return e
		},
		"over a year": func() error {
			_, e := f.a.MintScopedKey(ctx, "tts", "", RoleOperator, "127.0.0.1", f.now.Add(MaxSpeechKeyTTL+time.Hour), ScopeSpeech)
			return e
		},
		// The longer limit belongs to the speech scope alone.
		"catalog over a day": func() error {
			_, e := f.a.MintScopedKey(ctx, "a", "", RoleAdmin, "", f.now.Add(48*time.Hour), ScopeCatalog)
			return e
		},
	}
	for name, fn := range bad {
		if fn() == nil {
			t.Errorf("%s: mint accepted it", name)
		}
	}
	for _, ip := range []string{"127.0.0.1", "::1"} {
		token, err := f.a.MintScopedKey(ctx, "tts-"+ip, "", RoleOperator, ip, year, ScopeSpeech)
		if err != nil {
			t.Fatalf("a speech key bound to %s at exactly a year: %v", ip, err)
		}
		if id, err := f.a.VerifyBearerFrom(ctx, ip, token, KindForge); err != nil || id.Scope != ScopeSpeech || id.Role != RoleOperator {
			t.Fatalf("identity from %s = %+v err=%v, want operator scoped to speech", ip, id, err)
		}
		// The binding is what keeps the key on the host: the same key from a tailnet address is refused.
		if _, err := f.a.VerifyBearerFrom(ctx, "100.64.0.9", token, KindForge); err == nil {
			t.Errorf("a key bound to %s was accepted from a tailnet address", ip)
		}
	}
}

// The MCP server was removed on 2026-12-03. An MCP key can no longer be minted; an old sk-mcp- row that is still in the store (and not revoked)
// authenticates nowhere, whichever kind the caller asks for; and the row can still be listed and revoked.
func TestMCPKeysAreRetired(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.a.MintKey(ctx, KindMCP, "agent-x", "", "", "", time.Time{}); !errors.Is(err, ErrMCPRetired) {
		t.Fatalf("minting an mcp key must fail with ErrMCPRetired, got %v", err)
	}

	// A legacy row, exactly as the old MintKey stored it (the store's CHECK constraint still allows the kind).
	const keyid, secret = "0123456789ab", "legacy_secret_legacy_secret_01"
	hash, _ := f.hasher.Hash(secret)
	if err := f.st.Keys().Create(ctx, store.APIKey{KeyID: keyid, Kind: string(KindMCP), Name: "legacy-agent", SecretHash: hash, CreatedAt: f.now}); err != nil {
		t.Fatalf("seed legacy mcp row: %v", err)
	}
	token := FormatToken(KindMCP, keyid, secret)
	for _, want := range []KeyKind{KindMCP, KindRouter, KindForge} {
		if _, err := f.a.VerifyBearer(token, want); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("an sk-mcp- token must not authenticate as %s, got %v", want, err)
		}
		if _, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", token, want); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("VerifyBearerFrom: an sk-mcp- token must not authenticate as %s, got %v", want, err)
		}
	}

	// The same keyid and secret under ANOTHER prefix must not open anything either: the secret hash does not depend on the prefix, and a
	// role-less identity would reach every authenticated-only reader (security review 2026-12-03, finding 5).
	for _, k := range []KeyKind{KindForge, KindRouter} {
		reprefixed := FormatToken(k, keyid, secret)
		if _, err := f.a.VerifyBearer(reprefixed, k); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("a legacy mcp row presented as %s must be refused through VerifyBearer, got %v", k, err)
		}
		if _, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", reprefixed, k); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("a legacy mcp row presented as %s must be refused through VerifyBearerFrom, got %v", k, err)
		}
	}
	// A normal forge key still works (the new check is about the stored kind, nothing else).
	good, err := f.a.MintKey(ctx, KindForge, "normal-viewer", "", RoleViewer, "", time.Time{})
	if err != nil {
		t.Fatalf("mint a normal forge key: %v", err)
	}
	if id, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", good, KindForge); err != nil || id.Role != RoleViewer {
		t.Fatalf("a normal forge key must still verify: %+v %v", id, err)
	}

	// The row is still listed and can still be revoked (that is why the kind stays recognised).
	keys, err := f.st.Keys().List(ctx, string(KindMCP))
	if err != nil || len(keys) != 1 || keys[0].KeyID != keyid {
		t.Fatalf("the legacy mcp row must still be listed: %v %+v", err, keys)
	}
	if err := f.a.RevokeKey(ctx, keyid); err != nil {
		t.Fatalf("revoking a legacy mcp row: %v", err)
	}
}

// The token prefix is the caller's claim; the stored row's kind is the truth. Every stored kind is tried under every prefix, through both verifiers:
// only a row whose (normalised) kind equals the prefix's kind may authenticate, and a mismatch is the same ErrUnauthenticated as a wrong secret
// (security review 2026-12-08, finding 1: a live router row re-prefixed sk-forge- used to yield a role-less forge identity, and a scoped forge row
// re-prefixed sk-router- used to open a0).
func TestStoredKindMustMatchTheTokenPrefix(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const secret = "stored_kind_secret_stored_kind_01"
	hash, _ := f.hasher.Hash(secret)
	rows := map[string]string{ // stored kind -> keyid
		"forge": "aaaaaaaaaaa1", "foundry": "aaaaaaaaaaa2", "router": "aaaaaaaaaaa3", "mcp": "aaaaaaaaaaa4",
	}
	for kind, keyid := range rows {
		role := ""
		if kind == "forge" || kind == "foundry" {
			role = string(RoleOperator)
		}
		if err := f.st.Keys().Create(ctx, store.APIKey{KeyID: keyid, Kind: kind, Name: "row-" + kind, SecretHash: hash, Role: role, CreatedAt: f.now}); err != nil {
			t.Fatalf("seed a %s row: %v", kind, err)
		}
	}
	normal := func(k string) KeyKind {
		if k == "foundry" {
			return KindForge
		}
		return KeyKind(k)
	}
	// Every refusal counts as a failed attempt against the caller's address and the limiter would start answering ErrRateLimited, so each attempt
	// comes from its own address.
	n := 0
	nextIP := func() string { n++; return fmt.Sprintf("10.%d.%d.%d", n/65025%250, n/255%255, n%255+1) }
	for rowKind, keyid := range rows {
		for _, prefix := range []string{"forge", "foundry", "router", "mcp"} {
			token := fmt.Sprintf("sk-%s-%s-%s", prefix, keyid, secret)
			wantKind := normal(prefix) // what each verifier is asked for: the kind the prefix names
			ok := normal(rowKind) == wantKind && rowKind != "mcp"
			for _, via := range []string{"VerifyBearer", "VerifyBearerFrom"} {
				var id Identity
				var err error
				if via == "VerifyBearer" {
					id, err = f.a.VerifyBearer(token, wantKind)
				} else {
					id, err = f.a.VerifyBearerFrom(ctx, nextIP(), token, wantKind)
				}
				if ok && err != nil {
					t.Errorf("%s: a %s row under the sk-%s- prefix must verify, got %v", via, rowKind, prefix, err)
				}
				if !ok && !errors.Is(err, ErrUnauthenticated) {
					t.Errorf("%s: a %s row under the sk-%s- prefix must be refused with ErrUnauthenticated, got %v (identity %+v)", via, rowKind, prefix, err, id)
				}
				if ok && wantKind == KindForge && id.Role != RoleOperator {
					t.Errorf("%s: a %s row must keep its role, got %q", via, rowKind, id.Role)
				}
			}
			// Asking for a different kind than the prefix names is refused whatever the row is (the existing Contract 2 rule).
			other := KindRouter
			if wantKind == KindRouter {
				other = KindForge
			}
			if _, err := f.a.VerifyBearer(token, other); !errors.Is(err, ErrUnauthenticated) {
				t.Errorf("a token asked for %s while it names %s must be refused, got %v", other, prefix, err)
			}
		}
	}
	// A minted router key still opens a0's path, and a minted forge key still opens the dashboard path.
	rt, err := f.a.MintKey(ctx, KindRouter, "consumer", "", "", "", time.Time{})
	if err != nil {
		t.Fatalf("mint a router key: %v", err)
	}
	if id, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", rt, KindRouter); err != nil || id.Kind != KindRouter || id.Role != "" {
		t.Fatalf("a normal router key must verify as a router identity: %+v %v", id, err)
	}
	ft, err := f.a.MintKey(ctx, KindForge, "viewer-x", "", RoleViewer, "", time.Time{})
	if err != nil {
		t.Fatalf("mint a forge key: %v", err)
	}
	if id, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", ft, KindForge); err != nil || id.Role != RoleViewer {
		t.Fatalf("a normal forge key must still verify with its role: %+v %v", id, err)
	}
	// ...and neither opens the other's door.
	if _, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", rt, KindForge); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("a router token must not open the dashboard, got %v", err)
	}
	if _, err := f.a.VerifyBearerFrom(ctx, "127.0.0.1", ft, KindRouter); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("a forge token must not open a0, got %v", err)
	}
}
