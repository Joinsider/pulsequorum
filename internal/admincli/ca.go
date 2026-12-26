// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// caTimeout bounds one "admin ca" call.
const caTimeout = 60 * time.Second

const caUsage = `usage: pulsequorum admin ca <action> [flags]

actions:
  status   [--json]                       show the CAs, the phase and what blocks the next one
  rotate   [--manual | --emergency] [--algorithm ml-dsa-65|ecdsa-p256] --yes
                                          introduce a new CA; without --yes only the preview
  activate [--force]                      let the new CA sign (manual rotation)
  finish   [--force]                      end the trust in the CA that no longer signs
  abort                                   return to the old CA

The node must be running. See docs/operations/ca-rotation.md before a rotation.
`

// caRequest is a parsed "admin ca" invocation.
type caRequest struct {
	req  *pb.RotateCARequest
	json bool
	yes  bool
}

func parseCAArgs(args []string, stderr io.Writer) (caRequest, error) {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, caUsage)
		return caRequest{}, usageError("ca needs an action")
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, _ = io.WriteString(stderr, caUsage)
		return caRequest{}, flag.ErrHelp
	}
	r := caRequest{req: &pb.RotateCARequest{}}
	fs := flag.NewFlagSet("ca "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = io.WriteString(stderr, caUsage) }
	algorithm := string(pki.DefaultAlgorithm)
	switch args[0] {
	case "status":
		r.req.Action = pb.RotateCARequest_ACTION_STATUS
		fs.BoolVar(&r.json, "json", false, "print JSON")
	case "rotate":
		r.req.Action = pb.RotateCARequest_ACTION_ROTATE
		fs.BoolVar(&r.req.Manual, "manual", false, "wait for activate and finish")
		fs.BoolVar(&r.req.Emergency, "emergency", false, "the key of the current CA is compromised")
		fs.StringVar(&algorithm, "algorithm", algorithm, "signature algorithm of the new CA and all node certificates")
		fs.BoolVar(&r.yes, "yes", false, "start the rotation")
	case "activate":
		r.req.Action = pb.RotateCARequest_ACTION_ACTIVATE
		fs.BoolVar(&r.req.Force, "force", false, "ignore unmet preconditions")
	case "finish":
		r.req.Action = pb.RotateCARequest_ACTION_FINISH
		fs.BoolVar(&r.req.Force, "force", false, "ignore unmet preconditions")
	case "abort":
		r.req.Action = pb.RotateCARequest_ACTION_ABORT
	default:
		_, _ = io.WriteString(stderr, caUsage)
		return caRequest{}, usageError("unknown ca action %q", args[0])
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return caRequest{}, err
		}
		return caRequest{}, usageError("%v", err)
	}
	if fs.NArg() > 0 {
		return caRequest{}, usageError("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if r.req.GetManual() && r.req.GetEmergency() {
		return caRequest{}, usageError("--manual and --emergency exclude each other")
	}
	if r.req.GetAction() == pb.RotateCARequest_ACTION_ROTATE {
		alg, err := pki.ParseAlgorithm(algorithm)
		if err != nil {
			return caRequest{}, usageError("--algorithm: %v", err)
		}
		r.req.Algorithm = clusterpki.AlgorithmToProto(alg)
	}
	return r, nil
}

// runCA shows or drives the CA rotation (ADR 0039, 5) through the running
// node, which forwards the request to the leader.
func runCA(ctx context.Context, cfg config.Config, args []string, env Env) error {
	r, err := parseCAArgs(args, env.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if cfg.ClusterAdvertise == "" {
		return errors.New("CLUSTER_ADVERTISE is not set; the command needs the address of this node")
	}
	id, err := nodeID(cfg.DataDir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, sqlite.StateFile)); err != nil {
		return fmt.Errorf("no state in %s: %w", cfg.DataDir, err)
	}
	ctx, cancel := context.WithTimeout(ctx, caTimeout)
	defer cancel()
	state, err := sqlite.OpenState(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { _ = state.Close() }()
	sec, err := voterSecurity(ctx, cfg.DataDir, id, state)
	if err != nil {
		return err
	}
	conn, err := clusternet.DialVoter(cfg.ClusterAdvertise, sec)
	if err != nil {
		return fmt.Errorf("connect to this node at %s: %w", cfg.ClusterAdvertise, err)
	}
	defer func() { _ = conn.Close() }()
	return callCA(ctx, pb.NewClusterServiceClient(conn), r, env.Stdout)
}

func callCA(ctx context.Context, client pb.ClusterServiceClient, r caRequest, out io.Writer) error {
	req := r.req
	preview := req.GetAction() == pb.RotateCARequest_ACTION_ROTATE && !r.yes
	if preview {
		req = &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS}
	}
	st, err := client.RotateCA(ctx, req)
	if err != nil {
		return caError(err)
	}
	if r.json {
		raw, err := protojson.MarshalOptions{Multiline: true, EmitUnpopulated: true}.Marshal(st)
		if err != nil {
			return fmt.Errorf("encode status: %w", err)
		}
		_, err = fmt.Fprintln(out, string(raw))
		return err
	}
	if err := printCAStatus(out, st); err != nil {
		return err
	}
	if preview {
		return printRotatePreview(out, r.req, st)
	}
	return nil
}

func caError(err error) error {
	switch status.Code(err) {
	case codes.FailedPrecondition:
		return errors.New(status.Convert(err).Message())
	case codes.Unavailable:
		return fmt.Errorf("not possible at the moment, retry: %s", status.Convert(err).Message())
	case codes.Unimplemented:
		return errors.New("the cluster is being updated: this node or the leader does not support the CA rotation yet")
	default:
		return fmt.Errorf("CA rotation: %w", err)
	}
}

func printRotatePreview(out io.Writer, req *pb.RotateCARequest, st *pb.RotateCAResponse) error {
	if st.GetPhase() != pb.RotateCAResponse_PHASE_NONE {
		_, err := fmt.Fprintln(out, "\npreview: a rotation is already in progress, a new one would be rejected")
		return err
	}
	text := "\npreview: a new CA is created and trusted, then it signs, then the old CA is removed.\n" +
		"Every node gets a new certificate without a restart; this takes one to two hours.\n"
	switch {
	case req.GetManual():
		text += "With --manual the cluster waits for \"admin ca activate\" and \"admin ca finish\".\n"
	case req.GetEmergency():
		text = "\npreview: EMERGENCY rotation. The new CA replaces the old one within about a minute.\n" +
			"There is no way back, and probes that do not follow in time must join again.\n"
	}
	text += "The new CA and all node certificates use " + caAlgorithmText(req.GetAlgorithm()) + ".\n"
	offline := 0
	for _, n := range st.GetNodes() {
		if !n.GetReachable() {
			offline++
		}
	}
	if offline > 0 {
		text += fmt.Sprintf("%d node(s) are not reachable: voters block the rotation, probes must join again afterwards.\n", offline)
	}
	_, err := fmt.Fprint(out, text+"Unused join tokens become invalid. Rerun with --yes to start.\n")
	return err
}

func caPhaseText(st *pb.RotateCAResponse) string {
	var s string
	switch st.GetPhase() {
	case pb.RotateCAResponse_PHASE_NONE:
		return "no rotation"
	case pb.RotateCAResponse_PHASE_TRUST:
		s = "1/2 trust: the new CA is trusted, the old one signs"
	case pb.RotateCAResponse_PHASE_ISSUE:
		s = "2/2 issue: the new CA signs, the old one is still trusted"
	case pb.RotateCAResponse_PHASE_ABORT:
		s = "aborted: the old CA signs again"
	default:
		return "unknown"
	}
	if st.GetEmergency() {
		s += " (emergency)"
	}
	if st.GetManual() {
		s += " (manual)"
	}
	return s + ", since " + caTime(st.GetPhaseSinceMs())
}

func caTime(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) }

func printCAStatus(out io.Writer, st *pb.RotateCAResponse) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "phase: %s\n\nCA\tSTATE\tALGORITHM\tEXPIRES\n", caPhaseText(st))
	for _, ca := range st.GetCas() {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", ca.GetFingerprint(), ca.GetState(), caAlgorithmText(ca.GetAlgorithm()), caTime(ca.GetNotAfterMs()))
	}
	_, _ = fmt.Fprint(w, "\nNODE\tNAME\tROLE\tREACHABLE\tTRUSTS NEW CA\tCERTIFICATE FROM\n")
	for _, n := range st.GetNodes() {
		issuer, trusts := n.GetIssuerFingerprint(), yesNo(n.GetTrustsNewCa())
		if issuer == "" {
			issuer = "unknown"
		}
		if !n.GetReachable() {
			trusts = "unknown"
		}
		// Names come from the nodes themselves; quoting keeps control
		// characters out of the terminal.
		_, _ = fmt.Fprintf(w, "%s\t%q\t%s\t%s\t%s\t%s\n", n.GetNodeId(), n.GetName(), n.GetRole(), yesNo(n.GetReachable()), trusts, issuer)
	}
	if len(st.GetBlockers()) > 0 {
		_, _ = fmt.Fprint(w, "\nwaiting for:\n")
		for _, b := range st.GetBlockers() {
			_, _ = fmt.Fprintf(w, "  - %s\n", b)
		}
	}
	return w.Flush()
}

func caAlgorithmText(alg pb.CAAlgorithm) string {
	if a, err := clusterpki.AlgorithmFromProto(alg); err == nil && a != "" {
		return string(a)
	}
	return "unknown"
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
