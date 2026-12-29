// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

const joinTokensTimeout = time.Minute

//nolint:gosec // G101: help text, not a credential
const joinTokensUsage = `usage: pulsequorum admin join-tokens <action>

actions:
  list                    show all open join tokens, without their secrets
  revoke <id>...          revoke open join tokens
  revoke --all            revoke all open join tokens

The node must be running and the cluster must have a leader. The command works
without a login, also with AUTH_MODE=oidc.
`

// runJoinTokens lists and revokes open join tokens (ADR 0049).
func runJoinTokens(ctx context.Context, cfg config.Config, args []string, env Env) error {
	ids, all, revoke, err := parseJoinTokensArgs(args, env.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, joinTokensTimeout)
	defer cancel()
	src, err := openBackupSource(ctx, cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	defer src.close()
	tokens, err := src.state.ListJoinTokens(ctx)
	if err != nil {
		return err
	}
	open := make(map[string]store.JoinToken, len(tokens))
	var order []string
	now := time.Now().UnixMilli()
	for _, t := range tokens {
		if t.Open(now) {
			open[t.ID] = t
			order = append(order, t.ID)
		}
	}
	if !revoke {
		return printJoinTokens(env.Stdout, order, open)
	}
	if all {
		ids = order
	}
	for _, id := range ids {
		if _, ok := open[id]; !ok {
			return fmt.Errorf("no open join token %q; nothing was revoked", id)
		}
	}
	leader, err := dialLeader(ctx, src.node)
	if err != nil {
		return err
	}
	defer leader.close()
	for _, id := range ids {
		cmd := cluster.NewDeleteJoinToken(uuid.NewString(), open[id].TenantID, id)
		cmd.Actor = &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:" + src.id}
		resp, err := leader.apply(ctx, cmd)
		if err != nil {
			return err
		}
		if resp.GetErrorCode() != "" {
			return fmt.Errorf("token %s: %s", id, resp.GetErrorMessage())
		}
		_, _ = fmt.Fprintf(env.Stdout, "Revoked join token %s.\n", id)
	}
	if len(ids) == 0 {
		_, _ = fmt.Fprintln(env.Stdout, "There are no open join tokens.")
	}
	return nil
}

func parseJoinTokensArgs(args []string, stderr io.Writer) (ids []string, all, revoke bool, err error) {
	usage := func() { _, _ = io.WriteString(stderr, joinTokensUsage) }
	if len(args) == 0 {
		usage()
		return nil, false, false, usageError("join-tokens needs an action")
	}
	fs := flag.NewFlagSet("join-tokens "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = usage
	switch args[0] {
	case "help", "-h", "--help":
		usage()
		return nil, false, false, flag.ErrHelp
	case "list":
	case "revoke":
		revoke = true
		fs.BoolVar(&all, "all", false, "revoke all open join tokens")
	default:
		usage()
		return nil, false, false, usageError("unknown join-tokens action %q", args[0])
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, false, false, err
		}
		return nil, false, false, usageError("%v", err)
	}
	ids = fs.Args()
	switch {
	case !revoke && len(ids) > 0:
		return nil, false, false, usageError("unexpected arguments: %s", strings.Join(ids, " "))
	case revoke && all == (len(ids) > 0):
		return nil, false, false, usageError("revoke needs token IDs or --all")
	}
	return ids, all, revoke, nil
}

func printJoinTokens(out io.Writer, order []string, open map[string]store.JoinToken) error {
	if len(order) == 0 {
		_, err := fmt.Fprintln(out, "There are no open join tokens.")
		return err
	}
	dash := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tROLE\tTENANT\tCREATED\tEXPIRES\tCREATED BY")
	for _, id := range order {
		t := open[id]
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Role, dash(t.TenantID),
			caTime(t.CreatedMs), caTime(t.ExpiresMs), dash(t.CreatedByUserID))
	}
	return w.Flush()
}
