// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Timings of the CA rotation (ADR 0039, 4).
const (
	caRotationInterval = 30 * time.Second
	// caEmergencyInterval replaces the interval while the old key is
	// considered compromised: every second of overlap counts.
	caEmergencyInterval = 2 * time.Second
	// caDwell is the minimum time in which the new CA is only trusted.
	caDwell = 2 * time.Minute
	// caRetireWait is how long the old CA stays trusted after every node has a
	// new certificate: the longest life of a connection. gRPC varies the
	// maximum age by up to 10 % and then lets calls finish for 30 s; a shorter
	// wait would cut off calls that are still running.
	caRetireWait    = clusternet.MaxConnectionAge*11/10 + 30*time.Second
	caStatusTimeout = 5 * time.Second
	// caViewTimeout bounds the question of a follower to the leader, which may
	// wait caStatusTimeout for an unreachable voter itself.
	caViewTimeout = caStatusTimeout + 2*time.Second
)

// Errors of the CA rotation.
var (
	// ErrCARotationLevel means that not all voters support the rotation yet.
	ErrCARotationLevel = errors.New("the cluster is being updated: a CA rotation needs all voters on the new version")
	// ErrMLDSALevel means that not all voters support an ML-DSA CA yet.
	ErrMLDSALevel = errors.New("the cluster is being updated: a CA with ml-dsa-65 needs all voters on the new version; ecdsa-p256 is possible now")
	// ErrCARotationInvalid rejects an action that does not fit the phase.
	ErrCARotationInvalid = errors.New("not possible in this phase of the CA rotation")
	// ErrCARotationBlocked means that preconditions are not met.
	ErrCARotationBlocked = errors.New("the CA rotation is not ready for the next phase")
)

// Phases of the rotation, short names of the protobuf values.
const (
	caPhaseNone  = pb.RotateCAResponse_PHASE_NONE
	caPhaseTrust = pb.RotateCAResponse_PHASE_TRUST
	caPhaseIssue = pb.RotateCAResponse_PHASE_ISSUE
	caPhaseAbort = pb.RotateCAResponse_PHASE_ABORT
)

// CARotator drives the CA rotation on the leader (ADR 0039, 4). The phase is
// in the replicated state, so a new leader continues where the old one
// stopped. The FSM guards the invariants; whether every node has followed
// depends on live state and is checked here.
type CARotator struct {
	Raft      Raft
	State     store.State
	Authority *clusterpki.Authority
	// Status asks another voter, Self returns the status of this node.
	Status StatusFunc
	Self   func(ctx context.Context) (*pb.GetStatusResponse, error)
	// Sessions returns the live probe sessions of all voters.
	Sessions func() map[string]ProbeSessionInfo
	Log      *slog.Logger
	Now      func() time.Time
	// Interval, Dwell and RetireWait override the timings; zero means the
	// defaults. Tests shorten them.
	Interval   time.Duration
	Dwell      time.Duration
	RetireWait time.Duration

	// opMu serializes the loop and the operator's actions.
	opMu sync.Mutex
	// mu guards the wait before the old CA is removed: since when all nodes
	// have a certificate of the CA followed. It is not replicated; a new leader
	// waits again, which only keeps the overlap longer.
	mu            sync.Mutex
	followed      string
	followedSince time.Time
}

// caRotation is the replicated part of a rotation.
type caRotation struct {
	phase  pb.RotateCAResponse_Phase
	cas    []store.ClusterCA
	active store.ClusterCA
	// other is the CA that does not sign; empty in caPhaseNone.
	other     store.ClusterCA
	emergency bool
	manual    bool
	sinceMs   int64
}

// target is the CA every node has to trust or use in this phase.
func (r caRotation) target() string {
	if r.phase == caPhaseTrust {
		return r.other.Fingerprint
	}
	return r.active.Fingerprint
}

// rotationOf derives the phase from the CAs, the active one first.
func rotationOf(cas []store.ClusterCA) (caRotation, error) {
	if len(cas) == 0 {
		return caRotation{}, clusterpki.ErrNoCA
	}
	r := caRotation{phase: caPhaseNone, cas: cas, active: cas[0]}
	if len(cas) == 1 {
		return r, nil
	}
	r.other = cas[1]
	r.sinceMs = r.active.ActivatedMs
	// The mode belongs to the CA that the rotation introduced.
	introduced := r.other
	switch {
	case r.other.State == store.CAStatePrevious:
		r.phase = caPhaseIssue
		introduced = r.active
	case r.other.ActivatedMs > 0:
		// It has been active before: rolled back.
		r.phase = caPhaseAbort
	default:
		r.phase = caPhaseTrust
		r.sinceMs = r.other.CreatedMs
	}
	r.emergency, r.manual = introduced.Emergency, introduced.Manual
	return r, nil
}

func (c *CARotator) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

func (c *CARotator) rotation(ctx context.Context) (caRotation, error) {
	cas, err := c.State.ListClusterCAs(ctx)
	if err != nil {
		return caRotation{}, fmt.Errorf("read cluster CAs: %w", err)
	}
	return rotationOf(cas)
}

// Run advances the rotation until ctx ends.
func (c *CARotator) Run(ctx context.Context) {
	for {
		c.tick(ctx)
		timer := time.NewTimer(c.wait(ctx))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *CARotator) wait(ctx context.Context) time.Duration {
	interval := orDefault(c.Interval, caRotationInterval)
	if r, err := c.rotation(ctx); err == nil && r.phase != caPhaseNone && r.emergency {
		return min(interval, caEmergencyInterval)
	}
	return interval
}

// tick moves the rotation to the next phase if nothing blocks it. An aborted
// rotation goes on even in manual mode: the operator has decided already.
func (c *CARotator) tick(ctx context.Context) {
	if !c.Raft.IsLeader() {
		c.resetFollowed()
		return
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	st, r, err := c.evaluate(ctx)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, clusterpki.ErrNoCA) {
			c.Log.Warn("checking the CA rotation failed", "err", err)
		}
		return
	}
	if r.phase == caPhaseNone || len(st.GetBlockers()) > 0 || (r.manual && r.phase != caPhaseAbort) {
		return
	}
	if err := c.advance(ctx, r, &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "ca-rotation"}); err != nil && ctx.Err() == nil {
		c.Log.Warn("advancing the CA rotation failed, retrying", "phase", r.phase, "err", err)
	}
}

// advance proposes the step out of the current phase.
func (c *CARotator) advance(ctx context.Context, r caRotation, actor *pb.Actor) error {
	if r.phase == caPhaseTrust {
		return c.activate(ctx, r.other.Fingerprint, actor)
	}
	return c.remove(ctx, r.other.Fingerprint, actor)
}

func (c *CARotator) activate(ctx context.Context, fingerprint string, actor *pb.Actor) error {
	if err := c.apply(ctx, cluster.NewActivateClusterCA(uuid.NewString(), actor, fingerprint)); err != nil {
		return err
	}
	c.resetFollowed()
	c.Log.Info("cluster CA activated", "fingerprint", fingerprint)
	return nil
}

func (c *CARotator) remove(ctx context.Context, fingerprint string, actor *pb.Actor) error {
	if err := c.apply(ctx, cluster.NewRemoveClusterCA(uuid.NewString(), actor, fingerprint)); err != nil {
		return err
	}
	c.resetFollowed()
	c.Log.Info("cluster CA removed, CA rotation finished", "fingerprint", fingerprint)
	return nil
}

func (c *CARotator) apply(ctx context.Context, cmd *pb.Command) error {
	callCtx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	res, err := c.Raft.Apply(callCtx, cmd)
	if err != nil {
		return err
	}
	return res.Err
}

// Do runs an operator's action on the leader and returns the state after it.
func (c *CARotator) Do(ctx context.Context, req *pb.RotateCARequest, actor *pb.Actor) (*pb.RotateCAResponse, error) {
	if !c.Raft.IsLeader() {
		return nil, ErrNotLeader
	}
	level, err := c.State.CommandLevel(ctx)
	if err != nil {
		return nil, fmt.Errorf("read command level: %w", err)
	}
	if level < cluster.CARotationCommandLevel && req.GetAction() != pb.RotateCARequest_ACTION_STATUS {
		return nil, ErrCARotationLevel
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	st, r, err := c.evaluate(ctx)
	if err != nil {
		return nil, err
	}
	switch req.GetAction() {
	case pb.RotateCARequest_ACTION_STATUS:
		return st, nil
	case pb.RotateCARequest_ACTION_ROTATE:
		err = c.start(ctx, r, req, actor)
	case pb.RotateCARequest_ACTION_ACTIVATE:
		err = c.step(ctx, st, r, r.phase == caPhaseTrust, req.GetForce(), actor)
	case pb.RotateCARequest_ACTION_FINISH:
		err = c.step(ctx, st, r, r.phase == caPhaseIssue || r.phase == caPhaseAbort, req.GetForce(), actor)
	case pb.RotateCARequest_ACTION_ABORT:
		err = c.abort(ctx, r, actor)
	default:
		err = fmt.Errorf("%w: unknown action", ErrCARotationInvalid)
	}
	if err != nil {
		return nil, err
	}
	st, _, err = c.evaluate(ctx)
	return st, err
}

func (c *CARotator) step(ctx context.Context, st *pb.RotateCAResponse, r caRotation, allowed, force bool, actor *pb.Actor) error {
	if !allowed {
		return ErrCARotationInvalid
	}
	if blockers := st.GetBlockers(); len(blockers) > 0 {
		if !force {
			return fmt.Errorf("%w: %s", ErrCARotationBlocked, strings.Join(blockers, "; "))
		}
		c.Log.Warn("CA rotation forced with unmet preconditions", "phase", r.phase, "blockers", blockers, "actor", actor.GetId())
	}
	return c.advance(ctx, r, actor)
}

func (c *CARotator) start(ctx context.Context, r caRotation, req *pb.RotateCARequest, actor *pb.Actor) error {
	var keepSerials []string
	switch {
	case r.phase != caPhaseNone:
		return fmt.Errorf("%w: a rotation is already in progress", ErrCARotationInvalid)
	case req.GetEmergency() && req.GetManual():
		return fmt.Errorf("%w: an emergency rotation cannot wait for manual steps", ErrCARotationInvalid)
	case req.GetEmergency():
		var err error
		keepSerials, err = c.checkRecorded(ctx)
		if err != nil {
			return err
		}
		level, err := c.State.CommandLevel(ctx)
		if err != nil {
			return fmt.Errorf("read command level: %w", err)
		}
		if level < cluster.HardeningCommandLevel {
			keepSerials = nil
		}
	}
	alg, err := c.newAlgorithm(ctx, req)
	if err != nil {
		return err
	}
	fp, err := c.Authority.AddNextWithAllowlist(ctx, actor, alg, req.GetEmergency(), req.GetManual(), keepSerials)
	if err != nil {
		return err
	}
	c.Log.Info("CA rotation started", "fingerprint", fp, "algorithm", alg, "emergency", req.GetEmergency(), "manual", req.GetManual(), "actor", actor.GetId())
	return nil
}

// newAlgorithm returns the algorithm of the CA to create, by default
// pki.DefaultAlgorithm. ML-DSA needs all voters on a version that knows it. A
// probe that cannot follow blocks the end of the rotation, which can be aborted.
func (c *CARotator) newAlgorithm(ctx context.Context, req *pb.RotateCARequest) (pki.Algorithm, error) {
	alg, err := clusterpki.AlgorithmFromProto(req.GetAlgorithm())
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrCARotationInvalid, err)
	}
	if alg == "" {
		alg = pki.DefaultAlgorithm
	}
	if alg != pki.MLDSA65 {
		return alg, nil
	}
	level, err := c.State.CommandLevel(ctx)
	if err != nil {
		return "", fmt.Errorf("read command level: %w", err)
	}
	if level < cluster.MLDSACommandLevel {
		return "", ErrMLDSALevel
	}
	return alg, nil
}

// checkRecorded makes sure that an emergency rotation does not lock out a
// voter: from its first step on, only recorded certificates of the old CA are
// accepted (ADR 0039, 7). It returns the sorted, deduplicated serials of the
// reachable voters so the FSM can prune other records under the compromised CA
// (ADR 0049, X-69fa1731b2).
func (c *CARotator) checkRecorded(ctx context.Context) ([]string, error) {
	voters, err := c.voterStatus(ctx)
	if err != nil {
		return nil, err
	}
	level, err := c.State.CommandLevel(ctx)
	if err != nil {
		return nil, fmt.Errorf("read command level: %w", err)
	}
	var missing []string
	keep := make([]string, 0, len(voters))
	for _, v := range voters {
		if v.status == nil {
			missing = append(missing, v.member.ID+" is not reachable")
			continue
		}
		serial := v.status.GetCertSerial()
		rec, err := c.State.GetIssuedCert(ctx, serial)
		switch {
		case errors.Is(err, store.ErrNotFound) || (err == nil && rec.NodeID != v.member.ID):
			missing = append(missing, v.member.ID+" has a certificate that was not recorded")
		case err != nil:
			return nil, fmt.Errorf("read issued certificate: %w", err)
		case level >= cluster.HardeningCommandLevel && rec.CertFingerprint == "":
			missing = append(missing, v.member.ID+" has a certificate from before the update, which it replaces on its own")
		default:
			keep = append(keep, serial)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: these voters would be locked out: %s", ErrCARotationBlocked, strings.Join(missing, "; "))
	}
	slices.Sort(keep)
	return slices.Compact(keep), nil
}

// abort returns to the old CA. Before the activation nobody has a certificate
// of the new one, so it is removed at once; afterwards the loop removes it when
// all nodes are back.
func (c *CARotator) abort(ctx context.Context, r caRotation, actor *pb.Actor) error {
	switch {
	case r.phase == caPhaseNone || r.phase == caPhaseAbort:
		return ErrCARotationInvalid
	case r.emergency:
		return fmt.Errorf("%w: an emergency rotation cannot return to the compromised CA", ErrCARotationInvalid)
	case r.phase == caPhaseTrust:
		return c.remove(ctx, r.other.Fingerprint, actor)
	}
	return c.activate(ctx, r.other.Fingerprint, actor)
}

type voterState struct {
	member cluster.Member
	// status is nil if the voter did not answer.
	status *pb.GetStatusResponse
}

// voterStatus asks all Raft members at once. Non-voters count too: they
// become voters next.
func (c *CARotator) voterStatus(ctx context.Context) ([]voterState, error) {
	members, _, err := c.Raft.Members()
	if err != nil {
		return nil, fmt.Errorf("read cluster configuration: %w", err)
	}
	out := make([]voterState, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		out[i].member = m
		wg.Go(func() {
			callCtx, cancel := context.WithTimeout(ctx, caStatusTimeout)
			defer cancel()
			var st *pb.GetStatusResponse
			var err error
			if m.ID == c.Raft.ID() {
				st, err = c.Self(callCtx)
			} else {
				st, err = c.Status(callCtx, m.Address)
			}
			// The address could already belong to another node.
			if err == nil && st.GetNodeId() == m.ID {
				out[i].status = st
			}
		})
	}
	wg.Wait()
	return out, nil
}

// evaluate returns the state of the rotation with everything that blocks the
// next phase.
func (c *CARotator) evaluate(ctx context.Context) (*pb.RotateCAResponse, caRotation, error) {
	r, err := c.rotation(ctx)
	if err != nil {
		return nil, r, err
	}
	registry, err := c.State.ListNodes(ctx)
	if err != nil {
		return nil, r, fmt.Errorf("read node registry: %w", err)
	}
	voters, err := c.voterStatus(ctx)
	if err != nil {
		return nil, r, err
	}
	st := &pb.RotateCAResponse{Phase: r.phase, Emergency: r.emergency, Manual: r.manual, PhaseSinceMs: r.sinceMs}
	for _, ca := range r.cas {
		cert, err := x509.ParseCertificate(ca.CertDER)
		if err != nil {
			return nil, r, fmt.Errorf("parse cluster CA: %w", err)
		}
		alg, err := pki.AlgorithmOf(cert.PublicKey)
		if err != nil {
			return nil, r, fmt.Errorf("cluster CA: %w", err)
		}
		st.Cas = append(st.Cas, &pb.ClusterCAInfo{
			Algorithm:   clusterpki.AlgorithmToProto(alg),
			Fingerprint: ca.Fingerprint, State: string(ca.State), NotAfterMs: cert.NotAfter.UnixMilli(), CreatedMs: ca.CreatedMs,
		})
	}
	names := make(map[string]string, len(registry))
	for _, n := range registry {
		names[n.ID] = n.Name
	}
	for _, v := range voters {
		info, blocker := voterInfo(v, r)
		info.Name = names[v.member.ID]
		st.Nodes = append(st.Nodes, info)
		if blocker != "" {
			st.Blockers = append(st.Blockers, blocker)
		}
	}
	sessions := c.Sessions()
	for _, n := range registry {
		if n.Role != store.NodeRoleProbe {
			continue
		}
		session, connected := sessions[n.ID]
		info, blocker := probeInfo(n, session, connected, r)
		st.Nodes = append(st.Nodes, info)
		// After a compromise nobody waits for probes; they can join again.
		if blocker != "" && !r.emergency {
			st.Blockers = append(st.Blockers, blocker)
		}
	}
	if r.phase == caPhaseNone {
		st.Blockers = nil
		return st, r, nil
	}
	if blocker := c.waitBlocker(r, len(st.Blockers) == 0); blocker != "" {
		st.Blockers = append(st.Blockers, blocker)
	}
	return st, r, nil
}

func voterInfo(v voterState, r caRotation) (*pb.NodeCertificateInfo, string) {
	info := &pb.NodeCertificateInfo{NodeId: v.member.ID, Role: store.NodeRoleVoter}
	if v.status == nil {
		return info, "voter " + v.member.ID + " is not reachable"
	}
	info.Reachable = true
	info.IssuerFingerprint = v.status.GetCertIssuerFingerprint()
	info.KekFingerprints = v.status.GetKekFingerprints()
	info.TrustsNewCa = slices.Contains(v.status.GetTrustBundleFingerprints(), r.target())
	return info, followBlocker("voter "+v.member.ID, info, r)
}

// probeInfo judges a probe by what it reported when its session started. A
// probe that is offline does not block: it has to join again if it misses the
// rotation. One that is only between two sessions does.
func probeInfo(n store.Node, s ProbeSessionInfo, connected bool, r caRotation) (*pb.NodeCertificateInfo, string) {
	info := &pb.NodeCertificateInfo{NodeId: n.ID, Name: n.Name, Role: store.NodeRoleProbe, Reachable: connected}
	if !connected {
		if n.Healthy {
			return info, "probe " + n.ID + " has no session at the moment"
		}
		return info, ""
	}
	info.IssuerFingerprint = s.IssuerFingerprint
	info.TrustsNewCa = slices.Contains(s.BundleFingerprints, r.target())
	return info, followBlocker("probe "+n.ID, info, r)
}

func followBlocker(node string, info *pb.NodeCertificateInfo, r caRotation) string {
	switch {
	case r.phase == caPhaseTrust && !info.GetTrustsNewCa():
		return node + " does not trust the new CA yet"
	case r.phase != caPhaseTrust && info.GetIssuerFingerprint() != r.active.Fingerprint:
		return node + " has no certificate of the active CA yet"
	}
	return ""
}

// waitBlocker holds the phase for its minimum time. An emergency does not
// wait. An aborted rotation neither: the nodes close the connections of the
// removed CA themselves.
func (c *CARotator) waitBlocker(r caRotation, allFollowed bool) string {
	if r.emergency || r.phase == caPhaseAbort {
		return ""
	}
	now := c.now()
	if r.phase == caPhaseTrust {
		return waitUntil(time.UnixMilli(r.sinceMs).Add(orDefault(c.Dwell, caDwell)), now, "the new CA is only trusted until")
	}
	if !c.Raft.IsLeader() {
		// The start of the wait is not replicated (see CARotator.followed).
		if !allFollowed {
			return ""
		}
		return "connections of the old CA may still be open; only the leader knows until when"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !allFollowed {
		c.followed, c.followedSince = "", time.Time{}
		return ""
	}
	if c.followed != r.active.Fingerprint {
		c.followed, c.followedSince = r.active.Fingerprint, now
	}
	return waitUntil(c.followedSince.Add(orDefault(c.RetireWait, caRetireWait)), now, "connections of the old CA may be open until")
}

func waitUntil(at, now time.Time, what string) string {
	if !now.Before(at) {
		return ""
	}
	return what + " " + at.UTC().Format(time.RFC3339)
}

func (c *CARotator) resetFollowed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.followed, c.followedSince = "", time.Time{}
}

// JoinReady is the clusterpki.Authority.JoinReady of a cluster: after an
// activation a join token pins the active CA, so a joining node would reject
// every voter that still has a certificate of the other one (ADR 0039, 3).
// It works on every voter.
func (c *CARotator) JoinReady(ctx context.Context) error {
	r, err := c.rotation(ctx)
	if err != nil {
		return err
	}
	if r.phase != caPhaseIssue && r.phase != caPhaseAbort {
		return nil
	}
	voters, err := c.voterStatus(ctx)
	if err != nil {
		return err
	}
	for _, v := range voters {
		if v.status.GetCertIssuerFingerprint() != r.active.Fingerprint {
			return clusterpki.ErrRotationInProgress
		}
	}
	return nil
}

// View returns the state of the rotation as this node sees it. Only the leader
// knows how long the retire phase still waits; see Service.CAView.
func (c *CARotator) View(ctx context.Context) (*pb.RotateCAResponse, error) {
	st, _, err := c.evaluate(ctx)
	return st, err
}
