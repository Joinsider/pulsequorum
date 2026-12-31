// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Local mode (ADR 0008): Argon2id passwords, EdDSA access tokens signed with
// keys from the replicated state, rotating refresh tokens stored as hashes.

const (
	// RefreshTTL is the sliding lifetime of a refresh token family.
	RefreshTTL = 14 * 24 * time.Hour
	// KeyRotation is how often a new signing key is created.
	KeyRotation = 30 * 24 * time.Hour
	// KeyOverlap keeps a retired key valid for verification.
	KeyOverlap = 24*time.Hour + AccessTTL
	keyOverlap = KeyOverlap
	setupTTL   = time.Hour
	// Throttling (FA-AUTH-04): free failures per account and per IP.
	accountFreeFailures = 5
	ipFreeFailures      = 20
	reloadMinInterval   = 10 * time.Second
	// keyRetryInterval is how often key maintenance retries while this node
	// has no active signing key.
	keyRetryInterval = 5 * time.Second
	applyTimeout     = 5 * time.Second
)

// Errors of the local authentication. Callers map them to one generic message
// so responses never reveal whether an account exists.
var (
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrInvalidSession     = errors.New("session is not valid")
	ErrSetupUnavailable   = errors.New("setup is not available")
	ErrWeakPassword       = fmt.Errorf("password must have %d to %d characters", MinPasswordLen, MaxPasswordLen)
)

// ThrottledError asks the client to wait.
type ThrottledError struct{ RetryAfter time.Duration }

func (e *ThrottledError) Error() string { return "too many failed attempts" }

// Applier proposes commands; cluster.Coordinator satisfies it.
type Applier interface {
	Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error)
}

// Keyring encrypts the private signing keys (*secrets.Keyring, ADR 0011).
type Keyring interface {
	Encrypt(plaintext []byte, aad string) (string, error)
	Decrypt(ctx context.Context, ciphertext, aad string) ([]byte, error)
}

// LocalOptions configure the local authentication.
type LocalOptions struct {
	State            store.State
	Cluster          Applier
	Keyring          Keyring
	Logger           *slog.Logger
	Now              func() time.Time
	SubscribeChanges func() (<-chan struct{}, func())
	// SyncRead waits until local state has caught up with the leader; used by
	// Logout so a lagging voter cannot silently skip revoking a session.
	SyncRead func(ctx context.Context) error
}

// Tokens are the result of a login, setup or refresh. RefreshToken goes into
// the HttpOnly cookie only.
type Tokens struct {
	AccessToken    string
	AccessExpires  time.Time
	RefreshToken   string
	RefreshExpires time.Time
}

// Local implements Authenticator for AUTH_MODE=local.
type Local struct {
	opts LocalOptions

	mu               sync.RWMutex
	keys             map[string]signingKey
	lastReload       time.Time
	subscribeChanges func() (<-chan struct{}, func())

	setupMu      sync.Mutex
	setupHash    string
	setupExpires time.Time

	accounts   *Throttle
	accountIPs *Throttle
	ips        *Throttle
}

type signingKey struct {
	alg     string
	pub     ed25519.PublicKey
	priv    []byte // Ed25519 private key or HMAC key, see TokenKey.Secret
	created time.Time
	retired time.Time // zero = active
}

var _ Authenticator = (*Local)(nil)

// NewLocal creates the local authentication.
func NewLocal(opts LocalOptions) *Local {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	// Global per-account cap uses a shorter max delay so an anonymous client
	// from another IP cannot keep the owner locked out for 15 minutes; the
	// account+IP throttle enforces the full progressive lockout.
	softAccount := &Throttle{Free: accountFreeFailures, Base: time.Second, Max: 10 * time.Second, Limit: 100_000}
	return &Local{opts: opts, keys: map[string]signingKey{},
		accounts: softAccount, accountIPs: NewThrottle(accountFreeFailures), ips: NewThrottle(ipFreeFailures)}
}

// asciiLower folds only ASCII A-Z to a-z so throttle keys match SQLite NOCASE
// collation and Unicode look-alikes cannot share or clear another account's bucket.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// RenewSigningKey encrypts the private part of a signing key again with the
// active data key (ADR 0049). It returns false if it already uses that key.
func RenewSigningKey(ctx context.Context, kr *secrets.Keyring, k store.SigningKey) (string, bool, error) {
	return kr.Renew(ctx, k.PrivateKeyEnc, privateKeyAAD(k.KID))
}

func privateKeyAAD(kid string) string { return "signing_keys/" + kid + "/private" }

// SetChangeSource registers an FSM change-notification source so
// RunKeyMaintenance reloads signing keys promptly when another voter rotates or
// revokes them (audit #10).
func (l *Local) SetChangeSource(fn func() (<-chan struct{}, func())) {
	l.mu.Lock()
	l.subscribeChanges = fn
	l.mu.Unlock()
}

func (l *Local) changeSource() func() (<-chan struct{}, func()) {
	l.mu.RLock()
	fn := l.subscribeChanges
	l.mu.RUnlock()
	if fn != nil {
		return fn
	}
	return l.opts.SubscribeChanges
}

// ReloadKeys reads the signing keys from the replicated state.
func (l *Local) ReloadKeys(ctx context.Context) error {
	stored, err := l.opts.State.ListSigningKeys(ctx)
	if err != nil {
		return err
	}
	cached := l.cachedSecrets()
	now := l.opts.Now()
	keys := make(map[string]signingKey, len(stored))
	for _, k := range stored {
		sk, keep, err := l.loadSigningKey(ctx, k, now, cached)
		if err != nil {
			return err
		}
		if keep {
			keys[k.KID] = sk
		}
	}
	l.mu.Lock()
	l.keys, l.lastReload = keys, now
	l.mu.Unlock()
	return nil
}

func (k signingKey) tokenKey() TokenKey {
	return TokenKey{Alg: k.alg, Secret: k.priv, Public: k.pub}
}

// cachedSecrets returns the decrypted key material already held, so a reload
// does not decrypt it again.
func (l *Local) cachedSecrets() map[string][]byte {
	l.mu.RLock()
	defer l.mu.RUnlock()
	cached := make(map[string][]byte, len(l.keys))
	for id, k := range l.keys {
		if k.priv != nil {
			cached[id] = k.priv
		}
	}
	return cached
}

func (l *Local) loadSigningKey(ctx context.Context, k store.SigningKey, now time.Time, cached map[string][]byte) (signingKey, bool, error) {
	sk := signingKey{alg: k.Alg, pub: ed25519.PublicKey(k.PublicKey), created: time.UnixMilli(k.CreatedMs)}
	if k.RetiredMs != 0 {
		sk.retired = time.UnixMilli(k.RetiredMs)
		if now.Sub(sk.retired) > keyOverlap {
			return signingKey{}, false, nil
		}
		// A retired EdDSA key verifies with its public key. An HMAC key
		// needs the secret for that.
		if k.Alg != algHS256 {
			return sk, true, nil
		}
	}
	if prev, ok := cached[k.KID]; ok {
		sk.priv = prev
		return sk, true, nil
	}
	priv, err := l.opts.Keyring.Decrypt(ctx, k.PrivateKeyEnc, privateKeyAAD(k.KID))
	if err != nil {
		return signingKey{}, false, fmt.Errorf("decrypt signing key %s: %w", k.KID, err)
	}
	sk.priv = priv
	if !sk.tokenKey().canSign() {
		return signingKey{}, false, fmt.Errorf("signing key %s: wrong private key size or unknown algorithm %q", k.KID, k.Alg)
	}
	return sk, true, nil
}

// active returns the newest active signing key.
func (l *Local) active() (string, signingKey, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var kid string
	var best signingKey
	for id, k := range l.keys {
		if k.retired.IsZero() && k.priv != nil && (kid == "" || k.created.After(best.created) || (k.created.Equal(best.created) && id > kid)) {
			kid, best = id, k
		}
	}
	return kid, best, kid != ""
}

// reloadIfStale reloads the signing keys unless the last reload is more
// recent than reloadMinInterval, so a burst of requests reloads only once.
func (l *Local) reloadIfStale(ctx context.Context) error {
	l.mu.RLock()
	stale := l.opts.Now().Sub(l.lastReload) > reloadMinInterval
	l.mu.RUnlock()
	if !stale {
		return nil
	}
	if err := l.ReloadKeys(ctx); err != nil {
		return fmt.Errorf("reload signing keys: %w", err)
	}
	return nil
}

// lookup is the KeyLookup for verification. An unknown key ID triggers a
// rate-limited reload (a new key from another voter, FA-AUTH-02).
func (l *Local) lookup(ctx context.Context) KeyLookup {
	return func(kid string) (TokenKey, bool) {
		l.mu.RLock()
		k, ok := l.keys[kid]
		stale := l.opts.Now().Sub(l.lastReload) > reloadMinInterval
		l.mu.RUnlock()
		if !ok && stale {
			if err := l.ReloadKeys(ctx); err != nil {
				l.opts.Logger.Warn("reloading signing keys failed", "err", err)
				return TokenKey{}, false
			}
			l.mu.RLock()
			k, ok = l.keys[kid]
			l.mu.RUnlock()
		}
		if !ok || (!k.retired.IsZero() && l.opts.Now().Sub(k.retired) > keyOverlap) {
			return TokenKey{}, false
		}
		return k.tokenKey(), true
	}
}

// EnsureSigningKey creates a signing key if there is none or the active one is
// older than KeyRotation, and retires the previous keys. Leader only.
func (l *Local) EnsureSigningKey(ctx context.Context) error {
	if err := l.ReloadKeys(ctx); err != nil {
		return err
	}
	level, err := l.opts.State.CommandLevel(ctx)
	if err != nil {
		return err
	}
	alg := signingAlg(level)
	now := l.opts.Now()
	// A change of the algorithm rotates at once (ADR 0050).
	if _, k, ok := l.active(); ok && k.alg == alg && now.Sub(k.created) < KeyRotation {
		return nil
	}
	kid := uuid.NewString()
	cmd, err := newSigningKeyCommand(l.opts.Keyring, kid, alg)
	if err != nil {
		return err
	}
	if _, err := l.apply(ctx, cmd); err != nil {
		return fmt.Errorf("store signing key: %w", err)
	}
	stored, err := l.opts.State.ListSigningKeys(ctx)
	if err != nil {
		return err
	}
	for _, k := range stored {
		if k.KID == kid || k.RetiredMs != 0 {
			continue
		}
		cmd, err := cluster.NewPutSigningKey("retire:"+k.KID, k.KID, cluster.SigningKeyDocument{
			Alg: k.Alg, PublicKey: k.PublicKey, PrivateKeyEnc: k.PrivateKeyEnc, RetiredMs: now.UnixMilli(),
		})
		if err != nil {
			return err
		}
		if _, err := l.apply(ctx, cmd); err != nil {
			return fmt.Errorf("retire signing key %s: %w", k.KID, err)
		}
	}
	l.opts.Logger.Info("created a new access token signing key", "kid", kid)
	return l.ReloadKeys(ctx)
}

// signingAlg is the algorithm of new signing keys at a stored command level.
func signingAlg(level uint32) string {
	if cluster.EffectiveCommandLevel(level) >= cluster.SymmetricTokenCommandLevel {
		return algHS256
	}
	return algEdDSA
}

// newSigningKeyCommand builds the command that stores a fresh signing key.
func newSigningKeyCommand(keyring Keyring, kid, alg string) (*pb.Command, error) {
	key, err := newTokenKey(alg)
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	enc, err := keyring.Encrypt(key.Secret, privateKeyAAD(kid))
	if err != nil {
		return nil, fmt.Errorf("encrypt signing key: %w", err)
	}
	return cluster.NewPutSigningKey("signing-key:"+kid, kid, cluster.SigningKeyDocument{Alg: key.Alg, PublicKey: key.Public, PrivateKeyEnc: enc})
}

// RotateSigningKeysCommands builds the Raft commands that create a fresh
// active signing key and retire every existing active or overlap-window key
// with no verification overlap (RetiredMs = 1).
func RotateSigningKeysCommands(keyring Keyring, stored []store.SigningKey, level uint32, now time.Time) (kid string, cmds []*pb.Command, err error) {
	kid = uuid.NewString()
	createCmd, err := newSigningKeyCommand(keyring, kid, signingAlg(level))
	if err != nil {
		return "", nil, err
	}
	cmds = make([]*pb.Command, 0, 1+len(stored))
	cmds = append(cmds, createCmd)
	for _, k := range stored {
		if k.KID == kid || (k.RetiredMs != 0 && now.Sub(time.UnixMilli(k.RetiredMs)) > keyOverlap) {
			continue
		}
		// Fresh UUID request ID so keys already retired with "retire:<kid>"
		// are not deduplicated and have their overlap ended immediately.
		revokeCmd, err := cluster.NewPutSigningKey("revoke-signing-key:"+uuid.NewString(), k.KID, cluster.SigningKeyDocument{
			Alg: k.Alg, PublicKey: k.PublicKey, PrivateKeyEnc: k.PrivateKeyEnc, RetiredMs: 1,
		})
		if err != nil {
			return "", nil, err
		}
		cmds = append(cmds, revokeCmd)
	}
	return kid, cmds, nil
}

// RotateSigningKeysImmediately creates a new active signing key and retires
// all previous active and overlap-window keys with no verification overlap
// (RetiredMs = 1). Use after removing a voter so the removed node cannot mint
// access tokens with keys it still holds (audit #10).
func (l *Local) RotateSigningKeysImmediately(ctx context.Context) error {
	stored, err := l.opts.State.ListSigningKeys(ctx)
	if err != nil {
		return err
	}
	level, err := l.opts.State.CommandLevel(ctx)
	if err != nil {
		return err
	}
	kid, cmds, err := RotateSigningKeysCommands(l.opts.Keyring, stored, level, l.opts.Now())
	if err != nil {
		return err
	}
	if _, err := l.apply(ctx, cmds[0]); err != nil {
		return fmt.Errorf("store signing key: %w", err)
	}
	for _, revokeCmd := range cmds[1:] {
		if _, err := l.apply(ctx, revokeCmd); err != nil {
			return fmt.Errorf("revoke signing key %s: %w", revokeCmd.GetPutEntity().GetId(), err)
		}
	}
	l.opts.Logger.Info("rotated access token signing keys immediately", "kid", kid)
	return l.ReloadKeys(ctx)
}

// RunKeyMaintenance keeps the signing keys current: the leader rotates them,
// every node reloads them regularly and promptly after FSM changes.
// While no active key is loaded, for example on a voter that has not caught
// up with the leader yet, it retries every keyRetryInterval instead.
func (l *Local) RunKeyMaintenance(ctx context.Context, isLeader func() bool, interval time.Duration) {
	var changes <-chan struct{}
	if sub := l.changeSource(); sub != nil {
		ch, unsubscribe := sub()
		defer unsubscribe()
		changes = ch
	}
	throttle := min(time.Second, interval)
	if throttle <= 0 {
		throttle = time.Second
	}
	for {
		l.maintainSigningKeysOnce(ctx, isLeader)
		wait := l.keyMaintenanceWait(isLeader, changes != nil, interval)
		if !l.waitKeyMaintenance(ctx, wait, throttle, changes) {
			return
		}
	}
}

func (l *Local) maintainSigningKeysOnce(ctx context.Context, isLeader func() bool) {
	var err error
	if isLeader() {
		err = l.EnsureSigningKey(ctx)
	} else {
		err = l.ReloadKeys(ctx)
	}
	if err != nil && ctx.Err() == nil {
		l.opts.Logger.Warn("signing key maintenance failed", "err", err)
	}
}

func (l *Local) keyMaintenanceWait(isLeader func() bool, hasChanges bool, interval time.Duration) time.Duration {
	wait := interval
	if !hasChanges && !isLeader() {
		wait = min(interval, reloadMinInterval)
	}
	if _, _, ok := l.active(); !ok {
		wait = min(interval, keyRetryInterval)
	}
	return wait
}

func (l *Local) waitKeyMaintenance(ctx context.Context, wait, throttle time.Duration, changes <-chan struct{}) bool {
	timer := time.NewTimer(wait)
	select {
	case <-ctx.Done():
		timer.Stop()
		return false
	case <-timer.C:
		return true
	case <-changes:
		timer.Stop()
		t := time.NewTimer(throttle)
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
		if err := l.ReloadKeys(ctx); err != nil && ctx.Err() == nil {
			l.opts.Logger.Warn("reloading signing keys after state change failed", "err", err)
		}
		return true
	}
}

// PrepareSetup creates the one-time setup token if no user exists yet
// (FA-AUTH-01). The token is returned for the startup log; only its hash is
// kept, for one hour.
func (l *Local) PrepareSetup(ctx context.Context) (string, bool, error) {
	n, err := l.opts.State.CountUsers(ctx)
	if err != nil || n > 0 {
		return "", false, err
	}
	token, err := NewOpaqueToken()
	if err != nil {
		return "", false, err
	}
	l.setupMu.Lock()
	l.setupHash, l.setupExpires = HashToken(token), l.opts.Now().Add(setupTTL)
	l.setupMu.Unlock()
	return token, true, nil
}

// Setup creates the first platform admin with the setup token and logs it in.
func (l *Local) Setup(ctx context.Context, token, username, displayName, password string) (Tokens, error) {
	l.setupMu.Lock()
	valid := l.setupHash != "" && l.opts.Now().Before(l.setupExpires) && TokenMatches(token, l.setupHash)
	l.setupMu.Unlock()
	if !valid {
		return Tokens{}, ErrSetupUnavailable
	}
	if err := CheckPassword(password); err != nil {
		return Tokens{}, err
	}
	hash, err := HashPasswordContext(ctx, password)
	if err != nil {
		return Tokens{}, err
	}
	id := uuid.NewString()
	cmd, err := cluster.NewPutUser(uuid.NewString(), cluster.DefaultTenantID, id, cluster.UserDocument{
		Username: strings.TrimSpace(username), DisplayName: displayName, PasswordHash: hash,
		Role: string(RolePlatformAdmin), Setup: true,
	}, 0)
	if err != nil {
		return Tokens{}, err
	}
	if _, err := l.apply(ctx, cmd); err != nil {
		return Tokens{}, err
	}
	l.setupMu.Lock()
	l.setupHash = ""
	l.setupMu.Unlock()
	u, err := l.opts.State.GetUser(ctx, cluster.DefaultTenantID, id)
	if err != nil {
		return Tokens{}, err
	}
	return l.startSession(ctx, u)
}

// CheckPassword enforces the length policy (NFA-SEC-03, OWASP).
func CheckPassword(password string) error {
	if len(password) < MinPasswordLen || len(password) > MaxPasswordLen {
		return ErrWeakPassword
	}
	return nil
}

// rejectUsername fails a login with an empty or overlong user name. Only the IP
// is throttled: unbounded user names are never stored in the throttle maps.
func (l *Local) rejectUsername(ctx context.Context, password, ipKey string, now time.Time) error {
	if wait := l.ips.Reserve(ipKey, now); wait > 0 {
		return &ThrottledError{RetryAfter: wait}
	}
	if len(password) > MaxPasswordLen {
		password = password[:MaxPasswordLen]
	}
	if err := DummyVerifyContext(ctx, password); err != nil {
		l.ips.CancelReserved(ipKey)
		return err
	}
	l.ips.FailReserved(ipKey, now)
	return ErrInvalidCredentials
}

// loginAttempt is a login that holds a reservation in all three throttles. It
// ends with exactly one of cancel, fail or succeed.
type loginAttempt struct {
	l                               *Local
	accountKey, accountIPKey, ipKey string
	now                             time.Time
}

// reserveLogin reserves the three throttles of a login, or none of them.
func (l *Local) reserveLogin(folded, normIP, ipKey string, now time.Time) (loginAttempt, error) {
	a := loginAttempt{l: l, accountKey: "u:" + folded, accountIPKey: "uip:" + folded + "|" + normIP, ipKey: ipKey, now: now}
	if wait := l.accountIPs.Reserve(a.accountIPKey, now); wait > 0 {
		return loginAttempt{}, &ThrottledError{RetryAfter: wait}
	}
	if wait := l.accounts.Reserve(a.accountKey, now); wait > 0 {
		l.accountIPs.CancelReserved(a.accountIPKey)
		return loginAttempt{}, &ThrottledError{RetryAfter: wait}
	}
	if wait := l.ips.Reserve(ipKey, now); wait > 0 {
		l.accountIPs.CancelReserved(a.accountIPKey)
		l.accounts.CancelReserved(a.accountKey)
		return loginAttempt{}, &ThrottledError{RetryAfter: wait}
	}
	return a, nil
}

func (a loginAttempt) fail() {
	a.l.accountIPs.FailReserved(a.accountIPKey, a.now)
	a.l.accounts.FailReserved(a.accountKey, a.now)
	a.l.ips.FailReserved(a.ipKey, a.now)
}

func (a loginAttempt) cancel() {
	a.l.accountIPs.CancelReserved(a.accountIPKey)
	a.l.accounts.CancelReserved(a.accountKey)
	a.l.ips.CancelReserved(a.ipKey)
}

// succeed clears the account throttles; the IP throttle keeps its failures.
func (a loginAttempt) succeed() {
	a.l.accountIPs.SucceedReserved(a.accountIPKey)
	a.l.accounts.SucceedReserved(a.accountKey)
	a.l.ips.CancelReserved(a.ipKey)
}

// reject spends the time of a password check and records the failure.
func (a loginAttempt) reject(ctx context.Context, password string) error {
	if err := DummyVerifyContext(ctx, password); err != nil {
		a.cancel()
		return err
	}
	a.fail()
	return ErrInvalidCredentials
}

// Login checks the credentials with throttling per account, account+IP, and IP
// (FA-AUTH-04) and starts a session.
func (l *Local) Login(ctx context.Context, username, password, clientIP string) (Tokens, error) {
	now := l.opts.Now()
	normIP := ratelimit.NormalizeIPKeyString(clientIP)
	ipKey := "ip:" + normIP
	trimmed := strings.TrimSpace(username)
	if len(trimmed) == 0 || len(trimmed) > 64 {
		return Tokens{}, l.rejectUsername(ctx, password, ipKey, now)
	}

	attempt, err := l.reserveLogin(asciiLower(trimmed), normIP, ipKey, now)
	if err != nil {
		return Tokens{}, err
	}

	if len(password) > MaxPasswordLen {
		// No stored password is that long. Hash a bounded prefix only to keep
		// the timing of a normal failure, then fail.
		return Tokens{}, attempt.reject(ctx, password[:MaxPasswordLen])
	}
	u, err := l.opts.State.GetUserByUsername(ctx, trimmed)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Tokens{}, attempt.reject(ctx, password)
	case err != nil:
		attempt.cancel()
		return Tokens{}, err
	}
	ok, _, err := VerifyPasswordContext(ctx, password, u.PasswordHash)
	if errors.Is(err, ErrPasswordBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		attempt.cancel()
		return Tokens{}, err
	}
	if err != nil || !ok || u.Disabled {
		attempt.fail()
		return Tokens{}, ErrInvalidCredentials
	}
	attempt.succeed()
	if err := l.checkTenant(ctx, u.TenantID); err != nil {
		return Tokens{}, err
	}
	return l.startSession(ctx, u)
}

// ErrTenantSuspended rejects the users of a suspended tenant (ADR 0029). It
// wraps ErrForbidden and is answered with 403.
var ErrTenantSuspended = fmt.Errorf("%w: tenant is suspended", ErrForbidden)

// checkTenant rejects users of a missing, reserved or suspended tenant
// (ADR 0025, 0029). A missing tenant means the tenant was deleted.
func (l *Local) checkTenant(ctx context.Context, tenantID string) error {
	if tenantID == store.SystemTenantID {
		return ErrUnauthenticated
	}
	t, err := l.opts.State.GetTenant(ctx, tenantID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrUnauthenticated
	case err != nil:
		return fmt.Errorf("tenant lookup: %w", err)
	case t.Suspended:
		return ErrTenantSuspended
	}
	return nil
}

// startSession creates a token family and the first token pair.
func (l *Local) startSession(ctx context.Context, u store.User) (Tokens, error) {
	refresh, err := NewOpaqueToken()
	if err != nil {
		return Tokens{}, err
	}
	familyID := uuid.NewString()
	expires := l.opts.Now().Add(RefreshTTL)
	level, err := l.opts.State.CommandLevel(ctx)
	if err != nil {
		return Tokens{}, err
	}
	var cmd *pb.Command
	if cluster.EffectiveCommandLevel(level) >= cluster.HardeningCommandLevel {
		cmd = cluster.NewCreateSessionChecked(uuid.NewString(), u.TenantID, u.ID, HashToken(refresh), familyID, expires.UnixMilli(), cluster.SessionCheck{ExpectedUserRevision: u.Revision, ExpectedPasswordHash: u.PasswordHash})
	} else {
		cmd = cluster.NewCreateSession(uuid.NewString(), u.TenantID, u.ID, HashToken(refresh), familyID, expires.UnixMilli())
	}
	if _, err := l.apply(ctx, cmd); err != nil {
		return Tokens{}, err
	}
	access, accessExp, err := l.issue(ctx, u, familyID)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{AccessToken: access, AccessExpires: accessExp, RefreshToken: refresh, RefreshExpires: expires}, nil
}

func (l *Local) issue(ctx context.Context, u store.User, familyID string) (string, time.Time, error) {
	kid, key, ok := l.active()
	if !ok {
		// A voter that started before it had caught up with the leader
		// loaded no key; the leader's key has usually arrived by now.
		if err := l.reloadIfStale(ctx); err != nil {
			return "", time.Time{}, err
		}
		if kid, key, ok = l.active(); !ok {
			return "", time.Time{}, errors.New("no signing key available")
		}
	}
	now := l.opts.Now()
	exp := now.Add(AccessTTL)
	jti := uuid.NewString()
	if familyID != "" {
		jti = familyID + ":" + jti
	}
	token, err := SignAccessToken(kid, key.tokenKey(), Claims{
		Issuer: Issuer, Audience: Audience, Subject: u.ID, TenantID: u.TenantID, Roles: []string{u.Role},
		IssuedAt: now.Unix(), NotBefore: now.Unix(), ExpiresAt: exp.Unix(), ID: jti,
	})
	return token, exp, err
}

// Refresh rotates the refresh token (FA-AUTH-03). A reused token revokes its
// whole family in the FSM and fails here.
func (l *Local) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	if refreshToken == "" {
		return Tokens{}, ErrInvalidSession
	}
	next, err := NewOpaqueToken()
	if err != nil {
		return Tokens{}, err
	}
	expires := l.opts.Now().Add(RefreshTTL)
	res, err := l.apply(ctx, cluster.NewRotateSession(HashToken(refreshToken), HashToken(next), expires.UnixMilli()))
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, cluster.ErrInvalidCommand) {
		return Tokens{}, ErrInvalidSession
	}
	if err != nil {
		return Tokens{}, err
	}
	var r cluster.SessionResult
	if err := json.Unmarshal(res.Result, &r); err != nil {
		return Tokens{}, fmt.Errorf("decode session result: %w", err)
	}
	if r.Status == cluster.SessionReused {
		l.opts.Logger.Warn("refresh token reused; session family revoked", "tenant", r.TenantID, "user", r.UserID)
	}
	if r.Status != cluster.SessionRotated {
		return Tokens{}, ErrInvalidSession
	}
	u, err := l.opts.State.GetUser(ctx, r.TenantID, r.UserID)
	if err != nil {
		return Tokens{}, ErrInvalidSession
	}
	if err := l.checkTenant(ctx, u.TenantID); err != nil {
		if errors.Is(err, ErrUnauthenticated) {
			return Tokens{}, ErrInvalidSession
		}
		return Tokens{}, err
	}
	familyID := ""
	if s, serr := l.opts.State.GetSession(ctx, HashToken(next)); serr == nil {
		familyID = s.FamilyID
	}
	access, accessExp, err := l.issue(ctx, u, familyID)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{AccessToken: access, AccessExpires: accessExp, RefreshToken: next, RefreshExpires: expires}, nil
}

// Logout revokes the token family of a refresh token; unknown tokens are ignored
// only after syncing with the leader when SyncRead is configured.
func (l *Local) Logout(ctx context.Context, refreshToken string) error {
	if refreshToken == "" {
		return nil
	}
	hash := HashToken(refreshToken)
	s, err := l.opts.State.GetSession(ctx, hash)
	if errors.Is(err, store.ErrNotFound) && l.opts.SyncRead != nil {
		if serr := l.opts.SyncRead(ctx); serr != nil {
			return cluster.ErrNotApplied
		}
		s, err = l.opts.State.GetSession(ctx, hash)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = l.apply(ctx, cluster.NewRevokeFamily(uuid.NewString(), s.FamilyID))
	return err
}

// ChangePassword verifies the current password and stores the new one; the
// FSM revokes all sessions of the user (the caller starts a new one).
func (l *Local) ChangePassword(ctx context.Context, p Principal, current, next string) (Tokens, error) {
	// Check the new password policy before Argon2 verification or clearing the
	// account throttle counter.
	if err := CheckPassword(next); err != nil {
		return Tokens{}, err
	}
	u, err := l.opts.State.GetUser(ctx, p.TenantID, p.UserID)
	if err != nil {
		return Tokens{}, err
	}
	// A stolen access token must not allow unlimited guessing (FA-AUTH-04).
	now := l.opts.Now()
	accountKey := "u:" + asciiLower(u.Username)
	if wait := l.accounts.Reserve(accountKey, now); wait > 0 {
		return Tokens{}, &ThrottledError{RetryAfter: wait}
	}
	if len(current) > MaxPasswordLen {
		current = ""
	}
	ok, _, err := VerifyPasswordContext(ctx, current, u.PasswordHash)
	if errors.Is(err, ErrPasswordBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		l.accounts.CancelReserved(accountKey)
		return Tokens{}, err
	}
	if err != nil || !ok {
		l.accounts.FailReserved(accountKey, now)
		return Tokens{}, ErrInvalidCredentials
	}
	l.accounts.SucceedReserved(accountKey)
	hash, err := HashPasswordContext(ctx, next)
	if err != nil {
		return Tokens{}, err
	}
	cmd, err := cluster.NewPutUser(uuid.NewString(), u.TenantID, u.ID, cluster.UserDocument{
		Username: u.Username, DisplayName: u.DisplayName, PasswordHash: hash, Role: u.Role, Disabled: u.Disabled,
	}, u.Revision)
	if err != nil {
		return Tokens{}, err
	}
	actorName := p.Username
	if actorName == "" {
		actorName = u.Username
	}
	cmd.Actor = &pb.Actor{Kind: pb.Actor_KIND_USER, Id: p.UserID, Name: actorName}
	if _, err := l.apply(ctx, cmd); err != nil {
		return Tokens{}, err
	}
	u, err = l.opts.State.GetUser(ctx, u.TenantID, u.ID)
	if err != nil {
		return Tokens{}, err
	}
	return l.startSession(ctx, u)
}

// Authenticate implements Authenticator: a valid bearer token of an existing,
// enabled user. The role comes from the current user record, so role changes
// apply immediately. Tokens bound to a refresh family are rejected once that
// family is revoked.
func (l *Local) Authenticate(r *http.Request) (Principal, error) {
	header := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || token == "" {
		return Principal{}, ErrUnauthenticated
	}
	c, err := VerifyAccessToken(token, l.lookup(r.Context()), l.opts.Now())
	if err != nil {
		return Principal{}, ErrUnauthenticated
	}
	u, err := l.opts.State.GetUser(r.Context(), c.TenantID, c.Subject)
	if err != nil || u.Disabled || !ValidRole(Role(u.Role)) {
		return Principal{}, ErrUnauthenticated
	}
	if err := l.checkTenant(r.Context(), u.TenantID); err != nil {
		return Principal{}, err
	}
	var sessionFamilyID string
	if familyID, _, hasFamily := strings.Cut(c.ID, ":"); hasFamily && familyID != "" {
		revoked, err := l.opts.State.IsSessionFamilyRevoked(r.Context(), familyID)
		if err != nil || revoked {
			return Principal{}, ErrUnauthenticated
		}
		sessionFamilyID = familyID
	}
	return Principal{UserID: u.ID, Username: u.Username, TenantID: u.TenantID, SessionFamilyID: sessionFamilyID, Roles: []Role{Role(u.Role)},
		ExpiresAt: time.Unix(c.ExpiresAt, 0)}, nil
}

func (l *Local) apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	ctx, cancel := context.WithTimeout(ctx, applyTimeout)
	defer cancel()
	return l.opts.Cluster.Apply(ctx, cmd)
}

// CanAssignRole reports whether actor may give role to a user of its tenant:
// only platform admins create platform admins (FA-AUTH-09).
func CanAssignRole(actor Principal, role Role) bool {
	if !ValidRole(role) || !actor.CanAdmin() {
		return false
	}
	return role != RolePlatformAdmin || slices.Contains(actor.Roles, RolePlatformAdmin)
}
