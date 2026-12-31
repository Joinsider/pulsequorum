// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/alert"
	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/configsecret"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

const (
	// rotateKeysTimeout bounds one rotation, including the re-encryption of
	// every monitor and channel.
	rotateKeysTimeout = 30 * time.Minute
	// reencryptPasses is how often objects that changed meanwhile are retried.
	reencryptPasses = 3
)

// keySettleTime is how long the other nodes may still encrypt with the previous
// data key. Tests shorten it.
var keySettleTime = secrets.RefreshInterval + 2*time.Second

// keyRotation is an open connection to the cluster with the master keys of this
// node.
type keyRotation struct {
	src    *backupSource
	leader leaderConn
	kek    *secrets.KEK
	log    *slog.Logger
}

func (k *keyRotation) close() {
	k.leader.close()
	k.src.close()
}

func openKeyRotation(ctx context.Context, cfg config.Config, env Env) (*keyRotation, error) {
	kek, err := secrets.LoadKEKs(cfg.DataDir, cfg.MasterKeys())
	if err != nil {
		return nil, fmt.Errorf("master key: %w", err)
	}
	log := slog.New(slog.NewTextHandler(env.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	src, err := openBackupSource(ctx, cfg, log)
	if err != nil {
		return nil, err
	}
	stored, err := src.state.CommandLevel(ctx)
	if err != nil {
		src.close()
		return nil, err
	}
	if cluster.EffectiveCommandLevel(stored) < cluster.HardeningCommandLevel {
		src.close()
		return nil, errors.New("the cluster is being updated: not every voter supports this command yet")
	}
	leader, err := dialLeader(ctx, src.node)
	if err != nil {
		src.close()
		return nil, err
	}
	return &keyRotation{src: src, leader: leader, kek: kek, log: log}, nil
}

// apply proposes cmd and waits until the local state contains it. It returns the
// error code of the state machine, "" on success.
func (k *keyRotation) apply(ctx context.Context, cmd *pb.Command) (code string, err error) {
	cmd.Actor = &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:" + k.src.id}
	resp, err := k.leader.apply(ctx, cmd)
	if err != nil {
		return "", err
	}
	if resp.GetErrorCode() != "" {
		return resp.GetErrorCode(), fmt.Errorf("rejected: %s: %s", resp.GetErrorCode(), resp.GetErrorMessage())
	}
	return "", nil
}

// catchUp waits until the local state has everything the leader committed.
func (k *keyRotation) catchUp(ctx context.Context) error {
	src, closeConn, err := newReadIndexSource(k.src.node, k.src.state)
	if err != nil {
		return err
	}
	defer closeConn()
	_, err = waitReadIndex(ctx, src, readIndexTimeout)
	return err
}

// parseKeyFlags parses the flags of rotate-kek and rotate-dek. ok is false for
// --help.
func parseKeyFlags(name, usage string, args []string, env Env, more func(*flag.FlagSet)) (yes, ok bool, err error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	fs.BoolVar(&yes, "yes", false, "change the keys; without it only the preview")
	if more != nil {
		more(fs)
	}
	fs.Usage = func() {
		_, _ = fmt.Fprint(env.Stderr, usage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return false, false, nil
		}
		return false, false, usageError("%v", err)
	}
	if fs.NArg() > 0 {
		return false, false, usageError("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return yes, true, nil
}

const rotateKEKUsage = `usage: pulsequorum admin rotate-kek [--yes]

Wraps all data keys with the new master key in one step (ADR 0049). Before that,
every voter must run with the new key as MASTER_KEY, MASTER_KEY_FILE or
DATA_DIR/master.key and the old one as MASTER_KEY_PREVIOUS or
MASTER_KEY_PREVIOUS_FILE. See docs/operations/key-rotation.md.

`

// runRotateKEK replaces the master key that wraps the data keys.
func runRotateKEK(ctx context.Context, cfg config.Config, args []string, env Env) error {
	yes, ok, err := parseKeyFlags("rotate-kek", rotateKEKUsage, args, env, nil)
	if err != nil || !ok {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, rotateKeysTimeout)
	defer cancel()
	k, err := openKeyRotation(ctx, cfg, env)
	if err != nil {
		return err
	}
	defer k.close()

	stored, err := k.src.state.ListSecretKeys(ctx)
	if err != nil {
		return err
	}
	if len(stored) == 0 {
		return errors.New("the cluster has no data keys yet")
	}
	used, err := k.kek.InUse(stored)
	if err != nil {
		return err
	}
	if used.Fingerprint == k.kek.Fingerprint {
		_, err = fmt.Fprintf(env.Stdout, "All %d data key(s) already use master key %s.\n"+
			"MASTER_KEY_PREVIOUS and MASTER_KEY_PREVIOUS_FILE are no longer needed.\n", len(stored), used.Fingerprint)
		return err
	}
	if err := k.votersHaveKey(ctx, k.kek.Fingerprint); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Stdout, "current master key: %s\nnew master key:     %s\ndata keys:          %d\n",
		used.Fingerprint, k.kek.Fingerprint, len(stored))
	if !yes {
		_, err = fmt.Fprintln(env.Stdout, "\npreview: every voter has the new key. Rerun with --yes to wrap the data keys with it.")
		return err
	}
	entries, err := cluster.RewrapSecretKeys(k.kek, stored)
	if err != nil {
		return err
	}
	if code, err := k.apply(ctx, cluster.NewRotateSecretKeys("rotate-kek:"+uuid.NewString(), entries)); err != nil {
		if code == cluster.CodeConflict {
			return fmt.Errorf("the data keys changed in the meantime, nothing was replaced; retry: %w", err)
		}
		return err
	}
	_, err = fmt.Fprint(env.Stdout, "\nAll data keys use the new master key.\n"+
		"Restart the voters without the previous key, one after the other, once each of them is up to date.\n"+
		"Whoever has the old key and an old copy of the data can still read the old data keys: if the key\n"+
		"leaked, also run \"pulsequorum admin rotate-dek\" and replace the secrets themselves.\n")
	return err
}

// votersHaveKey fails unless every Raft member answers and has loaded the key.
// A voter without it would stop as soon as it reads the new data keys.
func (k *keyRotation) votersHaveKey(ctx context.Context, fingerprint string) error {
	st, err := k.leader.client.RotateCA(ctx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS})
	if err != nil {
		return fmt.Errorf("ask the voters for their master keys: %w", err)
	}
	voters := 0
	var missing []string
	for _, n := range st.GetNodes() {
		if n.GetRole() != store.NodeRoleVoter {
			continue
		}
		voters++
		switch {
		case !n.GetReachable():
			missing = append(missing, fmt.Sprintf("%s (%q) is not reachable", n.GetNodeId(), n.GetName()))
		case !slices.Contains(n.GetKekFingerprints(), fingerprint):
			missing = append(missing, fmt.Sprintf("%s (%q) does not have the new master key", n.GetNodeId(), n.GetName()))
		}
	}
	if voters == 0 {
		return errors.New("the leader reported no voters")
	}
	if len(missing) > 0 {
		return fmt.Errorf("these voters would stop after the rotation:\n  - %s\n"+
			"start them with the new key and the old one as MASTER_KEY_PREVIOUS(_FILE), or remove them", strings.Join(missing, "\n  - "))
	}
	return nil
}

const rotateDEKUsage = `usage: pulsequorum admin rotate-dek [--reencrypt-only] [--yes]

Creates a new data key and encrypts the secrets of all monitors, channels and
token signing keys again with it (ADR 0049). Data keys that nothing uses any
more are marked as retired. See docs/operations/key-rotation.md.

`

// runRotateDEK replaces the data key and re-encrypts what it protects.
func runRotateDEK(ctx context.Context, cfg config.Config, args []string, env Env) error {
	var reencryptOnly bool
	yes, ok, err := parseKeyFlags("rotate-dek", rotateDEKUsage, args, env, func(fs *flag.FlagSet) {
		fs.BoolVar(&reencryptOnly, "reencrypt-only", false, "keep the active data key; finishes an interrupted run")
	})
	if err != nil || !ok {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, rotateKeysTimeout)
	defer cancel()
	k, err := openKeyRotation(ctx, cfg, env)
	if err != nil {
		return err
	}
	defer k.close()

	keyring := secrets.NewKeyring(k.kek, k.src.state.ListSecretKeys)
	if err := keyring.Reload(ctx); err != nil {
		return err
	}
	if !yes {
		_, err = fmt.Fprintf(env.Stdout, "active data key: %s\n\npreview: rerun with --yes to %s.\n", keyring.ActiveKeyID(),
			map[bool]string{false: "create a new data key and re-encrypt all secrets", true: "re-encrypt all secrets with this key"}[reencryptOnly])
		return err
	}
	if !reencryptOnly {
		if err := k.newDataKey(ctx, keyring, env); err != nil {
			return err
		}
	}
	changed, err := k.reencryptAll(ctx, keyring)
	if err != nil {
		return fmt.Errorf("%w\n%d object(s) were re-encrypted; all secrets stay readable. Rerun with --reencrypt-only --yes to finish", err, changed)
	}
	_, _ = fmt.Fprintf(env.Stdout, "Re-encrypted the secrets of %d object(s).\n", changed)
	return k.retireUnused(ctx, keyring.ActiveKeyID(), env)
}

func (k *keyRotation) newDataKey(ctx context.Context, keyring *secrets.Keyring, env Env) error {
	stored, err := k.src.state.ListSecretKeys(ctx)
	if err != nil {
		return err
	}
	cmd, id, err := cluster.NewSecretKey("rotate-dek:"+uuid.NewString(), k.kek, stored)
	if err != nil {
		return err
	}
	if _, err := k.apply(ctx, cmd); err != nil {
		return err
	}
	if err := k.catchUp(ctx); err != nil {
		return err
	}
	if err := keyring.Reload(ctx); err != nil {
		return err
	}
	if keyring.ActiveKeyID() != id {
		return errors.New("another data key became active in the meantime; retry")
	}
	_, _ = fmt.Fprintf(env.Stdout, "New data key: %s\nWaiting until all nodes use it...\n", id)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(keySettleTime):
	}
	return k.catchUp(ctx)
}

// reencryptAll encrypts every value that does not use the active key again. An
// object that somebody changed meanwhile is read again in the next pass. It
// returns the number of changed objects.
func (k *keyRotation) reencryptAll(ctx context.Context, keyring *secrets.Keyring) (int, error) {
	changed := 0
	for range reencryptPasses {
		cmds, err := k.staleObjects(ctx, keyring)
		if err != nil {
			return changed, err
		}
		if len(cmds) == 0 {
			return changed, nil
		}
		for _, cmd := range cmds {
			code, err := k.apply(ctx, cmd)
			switch {
			case err == nil:
				changed++
			case code == cluster.CodeConflict || code == cluster.CodeNotFound:
				// Changed or deleted; the next pass reads it again.
			default:
				return changed, err
			}
		}
		if err := k.catchUp(ctx); err != nil {
			return changed, err
		}
	}
	cmds, err := k.staleObjects(ctx, keyring)
	if err != nil {
		return changed, err
	}
	if len(cmds) > 0 {
		return changed, fmt.Errorf("%d object(s) kept changing", len(cmds))
	}
	return changed, nil
}

// staleObjects returns one command for each object with values under an older
// data key.
func (k *keyRotation) staleObjects(ctx context.Context, keyring *secrets.Keyring) ([]*pb.Command, error) {
	var out []*pb.Command
	add := func(t cluster.ReencryptTarget, values map[string]string) {
		if len(values) > 0 {
			out = append(out, cluster.NewReencryptSecrets("rotate-dek:"+uuid.NewString(), t, values))
		}
	}
	for _, collect := range []func(context.Context, *secrets.Keyring, reencryptAdd) error{
		k.staleMonitors, k.staleChannels, k.staleSigningKeys,
	} {
		if err := collect(ctx, keyring, add); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// reencryptAdd queues the re-encrypted values of one object.
type reencryptAdd func(cluster.ReencryptTarget, map[string]string)

func (k *keyRotation) staleMonitors(ctx context.Context, keyring *secrets.Keyring, add reencryptAdd) error {
	monitors, err := store.AllMonitors(ctx, k.src.state)
	if err != nil {
		return err
	}
	for _, m := range monitors {
		values := map[string]string{}
		for ptr, enc := range m.Secrets {
			n, renewed, err := keyring.Renew(ctx, enc, configsecret.AAD(m.ID, ptr))
			if err != nil {
				return fmt.Errorf("monitor %s: %w", m.ID, err)
			}
			if renewed {
				values[enc] = n
			}
		}
		add(cluster.ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_MONITOR, TenantID: m.TenantID, ID: m.ID}, values)
	}
	return nil
}

func (k *keyRotation) staleChannels(ctx context.Context, keyring *secrets.Keyring, add reencryptAdd) error {
	tenants, err := k.src.state.ListTenants(ctx)
	if err != nil {
		return err
	}
	for _, t := range tenants {
		channels, err := k.src.state.ListChannels(ctx, t.ID)
		if err != nil {
			return err
		}
		for _, ch := range channels {
			values, err := alert.RenewChannel(ctx, keyring, ch)
			if err != nil {
				return err
			}
			add(cluster.ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_CHANNEL, TenantID: t.ID, ID: ch.ID}, values)
		}
	}
	return nil
}

func (k *keyRotation) staleSigningKeys(ctx context.Context, keyring *secrets.Keyring, add reencryptAdd) error {
	signing, err := k.src.state.ListSigningKeys(ctx)
	if err != nil {
		return err
	}
	for _, sk := range signing {
		n, renewed, err := auth.RenewSigningKey(ctx, keyring, sk)
		if err != nil {
			return fmt.Errorf("signing key %s: %w", sk.KID, err)
		}
		if renewed {
			add(cluster.ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_SIGNING_KEY, ID: sk.KID}, map[string]string{sk.PrivateKeyEnc: n})
		}
	}
	return nil
}

// retireUnused marks the data keys that protect nothing any more. They are
// kept: a value written at the last moment stays readable. The key of the CA is
// not re-encrypted; a new CA gets the active data key.
func (k *keyRotation) retireUnused(ctx context.Context, active string, env Env) error {
	cas, err := k.src.state.ListClusterCAs(ctx)
	if err != nil {
		return err
	}
	inUse := map[string]bool{active: true}
	for _, ca := range cas {
		if id, ok := secrets.KeyID(ca.KeyEnc); ok && id != active {
			inUse[id] = true
			_, _ = fmt.Fprintf(env.Stdout, "Data key %s still protects the key of cluster CA %s. If it leaked, rotate the CA:\n"+
				"see docs/operations/ca-rotation.md.\n", id, ca.Fingerprint)
		}
	}
	stored, err := k.src.state.ListSecretKeys(ctx)
	if err != nil {
		return err
	}
	now, retired := time.Now().UnixMilli(), 0
	entries := make([]*pb.RotateSecretKeys_Entry, 0, len(stored))
	for _, s := range stored {
		e := &pb.RotateSecretKeys_Entry{KeyId: s.KeyID, WrappedDek: s.WrappedDEK, KekFingerprint: s.KEKFingerprint, RetiredMs: s.RetiredMs}
		if s.RetiredMs == 0 && !inUse[s.KeyID] {
			e.RetiredMs = now
			retired++
		}
		entries = append(entries, e)
	}
	if retired > 0 {
		if _, err := k.apply(ctx, cluster.NewRotateSecretKeys("retire-dek:"+uuid.NewString(), entries)); err != nil {
			return fmt.Errorf("retire old data keys: %w", err)
		}
	}
	_, err = fmt.Fprintf(env.Stdout, "Retired %d old data key(s).\n", retired)
	return err
}

const rotateJWTUsage = `usage: pulsequorum admin rotate-jwt-keys [--yes]

Creates a new EdDSA access token signing key and invalidates all previous
active and overlap-window keys immediately with zero overlap (ADR 0049).
Only used with AUTH_MODE=local. See docs/operations/key-rotation.md.

`

// runRotateJWTKeys replaces local JWT access token signing keys immediately.
func runRotateJWTKeys(ctx context.Context, cfg config.Config, args []string, env Env) error {
	yes, ok, err := parseKeyFlags("rotate-jwt-keys", rotateJWTUsage, args, env, nil)
	if err != nil || !ok {
		return err
	}
	if cfg.AuthMode != config.AuthLocal {
		return errors.New("rotate-jwt-keys is only used with AUTH_MODE=local")
	}
	ctx, cancel := context.WithTimeout(ctx, rotateKeysTimeout)
	defer cancel()
	k, err := openKeyRotation(ctx, cfg, env)
	if err != nil {
		return err
	}
	defer k.close()

	keyring := secrets.NewKeyring(k.kek, k.src.state.ListSecretKeys)
	if err := keyring.Reload(ctx); err != nil {
		return err
	}
	stored, err := k.src.state.ListSigningKeys(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	active, overlap := 0, 0
	for _, sk := range stored {
		switch {
		case sk.RetiredMs == 0:
			active++
		case sk.RetiredMs > 1 && now.Sub(time.UnixMilli(sk.RetiredMs)) <= auth.KeyOverlap:
			overlap++
		}
	}
	_, _ = fmt.Fprintf(env.Stdout, "active signing keys:  %d\noverlap signing keys: %d\ndata key:             %s\n",
		active, overlap, keyring.ActiveKeyID())
	if !yes {
		_, err = fmt.Fprintln(env.Stdout, "\npreview: rerun with --yes to create a new signing key and invalidate all existing keys immediately.")
		return err
	}
	level, err := k.src.state.CommandLevel(ctx)
	if err != nil {
		return err
	}
	kid, cmds, err := auth.RotateSigningKeysCommands(keyring, stored, level, now)
	if err != nil {
		return err
	}
	for _, cmd := range cmds {
		if _, err := k.apply(ctx, cmd); err != nil {
			return err
		}
	}
	if err := k.catchUp(ctx); err != nil {
		return err
	}
	_, err = fmt.Fprintf(env.Stdout, "\nNew active signing key: %s\nInvalidated %d previous signing key(s).\n", kid, len(cmds)-1)
	return err
}
