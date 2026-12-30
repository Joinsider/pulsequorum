// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
	"github.com/joinsider/pulsequorum/internal/selfcheck"
	"github.com/joinsider/pulsequorum/internal/store"
)

// forwardedKey marks a Join forwarded by a follower, so it is forwarded at
// most once.
const forwardedKey = "uc-forwarded"

const errNotLeaderFormat = "not the leader; leader=%s"

// Access levels of the ClusterService and ReplicationService methods
// (clusternet.Authorize). Apply accepts forwarded commands from voters only: a
// voter is a full member and could propose any command itself, probes never
// write (FA-CLU-05). RemoveNode carries a platform admin's request that the
// forwarding voter has authorized; any voter could change the configuration
// itself, so it needs no more than a voter certificate. Replication runs
// between voters only; probe heartbeats reach the cluster through the probe
// gateway (P5).
var Access = map[string]clusternet.Access{
	pb.ClusterService_Join_FullMethodName:                 clusternet.Anonymous,
	pb.ClusterService_RenewCertificate_FullMethodName:     clusternet.AnyNode,
	pb.ClusterService_Apply_FullMethodName:                clusternet.VoterOnly,
	pb.ClusterService_GetStatus_FullMethodName:            clusternet.VoterOnly,
	pb.ClusterService_RemoveNode_FullMethodName:           clusternet.VoterOnly,
	pb.ClusterService_RestoreBackup_FullMethodName:        clusternet.VoterOnly,
	pb.ClusterService_RotateCA_FullMethodName:             clusternet.VoterOnly,
	pb.ReplicationService_StreamHeartbeats_FullMethodName: clusternet.VoterOnly,
	pb.ReplicationService_GetWatermarks_FullMethodName:    clusternet.VoterOnly,
	pb.ReplicationService_FetchRange_FullMethodName:       clusternet.VoterOnly,
	pb.ProbeService_Subscribe_FullMethodName:              clusternet.ProbeOnly,
	pb.ProbeService_UploadHeartbeats_FullMethodName:       clusternet.ProbeOnly,
}

// Node is the part of cluster.Node the service uses.
type Node interface {
	Raft
	Leader() (address, id string)
	// ApplyLocal proposes a forwarded command on the leader without forwarding it again.
	ApplyLocal(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error)
}

// KEK hands the generated master key to joining voters (ADR 0011 option B).
type KEK interface {
	Transferable() ([]byte, bool)
}

// Service implements ClusterService on the cluster port.
type Service struct {
	pb.UnimplementedClusterServiceServer

	Node      Node
	State     store.State
	Authority *clusterpki.Authority
	Manager   *Manager
	KEK       KEK
	// KEKFingerprint is sent to joining voters, so a voter with an external
	// key can check it uses the same one.
	KEKFingerprint string
	// KEKFingerprints are all loaded master keys, reported in GetStatus.
	KEKFingerprints []string
	// DialLeader returns a client for the leader at address (mTLS as voter).
	DialLeader func(address string) (pb.ClusterServiceClient, func(), error)
	Log        *slog.Logger
	// Clock is the wall clock of this node, reported in GetStatus; nil means
	// time.Now (ADR 0020).
	Clock func() time.Time
	// SelfCheck returns the latest result of the reference targets of this
	// node (ADR 0022). Nil means no targets are configured.
	SelfCheck func() selfcheck.Status
	// Own reports the signals of this node that the leader evaluates (ADR 0025).
	Own OwnSignals
	// SSRFProtection is whether SSRF protection is on for this node's checks
	// and notifications (ADR 0030); GetStatus reports it.
	SSRFProtection bool
	// Restore restores a backup on this node (ADR 0038, 4); nil disables
	// RestoreBackup. RestoreSpoolDir holds the incoming file (the data
	// directory).
	Restore         func(ctx context.Context, src io.ReadSeeker, o backup.Opener) (backup.Summary, error)
	RestoreSpoolDir string
	// Rotator runs the actions of RotateCA; nil disables it.
	Rotator *CARotator

	// renewLimiter is a pointer so tests may shallow-copy Service without
	// triggering copylocks.
	renewLimiter *ratelimit.Limiter
}

// renewInitMu guards lazy initialization of Service.renewLimiter.
var renewInitMu sync.Mutex

func (s *Service) allowRenew(ctx context.Context, nodeID string) bool {
	renewInitMu.Lock()
	if s.renewLimiter == nil {
		s.renewLimiter = &ratelimit.Limiter{
			Rate:  1.0 / 3600,
			Burst: 3,
			Limit: 10_000,
			Now:   s.now,
		}
	}
	lim := s.renewLimiter
	renewInitMu.Unlock()
	key := nodeID
	if s.State != nil {
		if cas, err := s.State.ListClusterCAs(ctx); err == nil && len(cas) > 0 {
			var b strings.Builder
			b.WriteString(nodeID)
			for _, ca := range cas {
				b.WriteByte('|')
				b.WriteString(string(ca.State))
				b.WriteByte(':')
				b.WriteString(ca.Fingerprint)
			}
			key = b.String()
		}
	}
	ok, _ := lim.Allow(key)
	return ok
}

// OwnSignals are the signals of this node that GetStatus reports (ADR 0025).
// Each function is optional; a nil one leaves its fields unset, which the
// leader reads as no signal.
type OwnSignals struct {
	// Incarnation returns the incarnation of metrics.db.
	Incarnation func() string
	// DiskFreeRatio returns the free share of the data directory, or a
	// negative value if it cannot be measured.
	DiskFreeRatio func() float64
	// WALBytes returns the WAL sizes of state.db and metrics.db.
	WALBytes func() (state, metrics int64)
	// CertNotAfter returns the expiry of the node certificate; zero if there is none.
	CertNotAfter func() time.Time
	// ClusterTrust returns the state of this node in a CA rotation.
	ClusterTrust func() ClusterTrust
	// ReplicationLagMs returns the largest lag to a connected peer in
	// milliseconds, -1 if a connected peer never caught up, 0 without peers.
	ReplicationLagMs func() int64
	// Checkpoint returns the index and fingerprint of the last FSM checkpoint.
	Checkpoint func() (index uint64, fingerprint string)
	// ProbeSessions returns the active probe sessions connected to this voter (ADR 0034).
	ProbeSessions func() []*pb.ProbeSession
	// MetricsImportPending reports that the cluster was restored from a backup
	// with metrics and this node has not imported them (ADR 0038, point 5).
	MetricsImportPending func(ctx context.Context) bool
}

// ClusterTrust says how far a node followed a CA rotation (ADR 0039, 4).
type ClusterTrust struct {
	// Issuer is the fingerprint of the CA of the node certificate, Serial its
	// serial, Bundle the fingerprints of the trusted CAs.
	Issuer string
	Serial string
	Bundle []string
}

var _ pb.ClusterServiceServer = (*Service)(nil)

// Join enrolls a node with a join token (FA-CLU-03, FA-PKI-02).
func (s *Service) Join(ctx context.Context, req *pb.JoinRequest) (*pb.JoinResponse, error) {
	if err := validateJoinRequestSizes(req); err != nil {
		return nil, err
	}
	info := req.GetNode()
	// A member with a valid certificate may move its own address without a
	// token (FA-CLU-10). Never forwarded: the leader must see the moving
	// node's own certificate, so it calls the leader directly.
	if peer, ok := clusternet.Peer(ctx); ok && req.GetTokenId() == "" {
		return s.handleSelfAddressMove(ctx, peer, info)
	}
	if req.GetTokenId() == "" {
		return nil, status.Error(codes.PermissionDenied, "join token required")
	}
	if !s.Node.IsLeader() {
		return s.forwardJoin(ctx, req)
	}
	if _, err := uuid.Parse(info.GetId()); err != nil {
		return nil, status.Error(codes.InvalidArgument, "node ID must be a UUID")
	}
	wantVoter := info.GetRole() != pb.NodeInfo_ROLE_PROBE
	tokenRole, err := s.validateJoinToken(ctx, req, info)
	if err != nil {
		return nil, err
	}
	if (tokenRole == pki.RoleVoter) != wantVoter {
		return nil, status.Error(codes.PermissionDenied, "the join token is for another role")
	}
	if wantVoter {
		if err := s.validateVoterJoin(ctx, info); err != nil {
			return nil, err
		}
	} else {
		if err := s.checkProbeNodeIDAvailable(info.GetId()); err != nil {
			return nil, err
		}
	}

	issued, err := s.redeemJoinToken(ctx, req, info)
	if err != nil {
		return nil, err
	}
	role := issued.Identity.Role
	if (role == pki.RoleVoter) != wantVoter {
		return nil, status.Error(codes.PermissionDenied, "the join token is for another role")
	}

	resp := &pb.JoinResponse{ClusterId: issued.Identity.ClusterID, CertificateChainDer: issued.ChainDER, CaBundleDer: issued.BundleDER}
	if role == pki.RoleVoter {
		if err := s.enrollVoter(ctx, info, resp); err != nil {
			return nil, err
		}
	} else {
		if err := s.checkProbeNodeIDAvailable(info.GetId()); err != nil {
			return nil, err
		}
		if err := s.enrollProbe(ctx, info, issued, resp); err != nil {
			return nil, err
		}
	}
	s.Log.Info("node joined", "node_id", info.GetId(), "role", role, "address", info.GetAdvertiseAddr())
	return resp, nil
}

func validateJoinRequestSizes(req *pb.JoinRequest) error {
	if len(req.GetTokenId()) > 128 || len(req.GetTokenSecret()) > 256 || len(req.GetCsrDer()) > 16384 {
		return status.Error(codes.InvalidArgument, "join request field exceeds maximum size")
	}
	info := req.GetNode()
	if len(info.GetId()) > 64 || len(info.GetAdvertiseAddr()) > 256 || len(info.GetName()) > 256 ||
		len(info.GetIncarnation()) > 64 || len(info.GetRegion()) > 64 || len(info.GetVersion()) > 64 {
		return status.Error(codes.InvalidArgument, "node info field exceeds maximum size")
	}
	if len(info.GetLabels()) > 32 || len(info.GetCapabilities()) > 32 {
		return status.Error(codes.InvalidArgument, "node info has too many entries")
	}
	for k, v := range info.GetLabels() {
		if len(k) > 128 || len(v) > 128 {
			return status.Error(codes.InvalidArgument, "node label exceeds maximum size")
		}
	}
	for _, c := range info.GetCapabilities() {
		if len(c) > 64 {
			return status.Error(codes.InvalidArgument, "node capability exceeds maximum size")
		}
	}
	return nil
}

func (s *Service) handleSelfAddressMove(ctx context.Context, peer pki.Identity, info *pb.NodeInfo) (*pb.JoinResponse, error) {
	if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get(forwardedKey)) > 0 {
		return nil, status.Error(codes.PermissionDenied, "address move cannot be forwarded")
	}
	if !s.Node.IsLeader() {
		_, leaderID := s.Node.Leader()
		return nil, status.Errorf(codes.FailedPrecondition, errNotLeaderFormat, leaderID)
	}
	return s.updateAddress(ctx, peer, info)
}

func (s *Service) validateJoinToken(ctx context.Context, req *pb.JoinRequest, info *pb.NodeInfo) (pki.Role, error) {
	bundle, _, err := s.Authority.Bundle(ctx)
	if err != nil {
		return "", status.Error(codes.Unavailable, "cluster CA is not ready")
	}
	token := pki.JoinToken{ID: req.GetTokenId(), Secret: req.GetTokenSecret(), Fingerprint: pki.Fingerprint(bundle[0])}
	role, err := s.Authority.ValidateJoinToken(ctx, token.String())
	switch {
	case errors.Is(err, clusterpki.ErrInvalidToken):
		s.Log.Warn("join rejected: invalid token", "node_id", info.GetId())
		return "", status.Error(codes.PermissionDenied, "invalid join token")
	case err != nil:
		return "", status.Error(codes.Unavailable, err.Error())
	}
	return role, nil
}

func (s *Service) checkProbeNodeIDAvailable(nodeID string) error {
	members, _, err := s.Node.Members()
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	for _, m := range members {
		if m.ID == nodeID {
			return status.Error(codes.AlreadyExists, "node ID belongs to a cluster member")
		}
	}
	return nil
}

func (s *Service) validateVoterJoin(ctx context.Context, info *pb.NodeInfo) error {
	if host, port, err := net.SplitHostPort(info.GetAdvertiseAddr()); err != nil || host == "" || port == "" {
		return status.Error(codes.InvalidArgument, "voter address must be host:port")
	}
	// Before the token is spent: a new node under a used address is
	// rejected with the old node ID (FA-CLU-08, ADR 0012 A5).
	var inUse *AddressInUseError
	if err := s.Manager.CheckAddress(info.GetId(), info.GetAdvertiseAddr()); errors.As(err, &inUse) {
		return status.Error(codes.AlreadyExists, inUse.Error())
	} else if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	if err := s.checkMasterKeySettled(ctx); err != nil {
		return err
	}
	// Before the token is spent: a binary that cannot apply the cluster's
	// command level must not become a voter (ADR 0018).
	return s.checkJoinLevel(ctx, info)
}

// checkMasterKeySettled rejects a join while the data keys are still wrapped
// with the previous master key: the new voter would get, or be compared with,
// a key that cannot read them (ADR 0049).
func (s *Service) checkMasterKeySettled(ctx context.Context) error {
	keys, err := s.State.ListSecretKeys(ctx)
	if err != nil {
		return status.Error(codes.Unavailable, "data keys are not readable")
	}
	for _, k := range keys {
		if k.KEKFingerprint != s.KEKFingerprint {
			return status.Error(codes.Unavailable, `a master key rotation is in progress: run "pulsequorum admin rotate-kek" first`)
		}
	}
	return nil
}

func (s *Service) redeemJoinToken(ctx context.Context, req *pb.JoinRequest, info *pb.NodeInfo) (clusterpki.Issued, error) {
	bundle, _, err := s.Authority.Bundle(ctx)
	if err != nil {
		return clusterpki.Issued{}, status.Error(codes.Unavailable, "cluster CA is not ready")
	}
	token := pki.JoinToken{ID: req.GetTokenId(), Secret: req.GetTokenSecret(), Fingerprint: pki.Fingerprint(bundle[0])}
	issued, err := s.Authority.Redeem(ctx, token.String(), info.GetId(), req.GetCsrDer())
	switch {
	case errors.Is(err, clusterpki.ErrInvalidToken):
		s.Log.Warn("join rejected: invalid token", "node_id", info.GetId())
		return clusterpki.Issued{}, status.Error(codes.PermissionDenied, "invalid join token")
	case errors.Is(err, clusterpki.ErrTokenNotSpent):
		return clusterpki.Issued{}, status.Error(codes.Unavailable, err.Error())
	case err != nil:
		return clusterpki.Issued{}, status.Error(codes.InvalidArgument, err.Error())
	}
	return issued, nil
}

func (s *Service) enrollVoter(ctx context.Context, info *pb.NodeInfo, resp *pb.JoinResponse) error {
	if err := s.Manager.AddVoter(ctx, info.GetId(), info.GetAdvertiseAddr()); err != nil {
		var inUse *AddressInUseError
		if errors.As(err, &inUse) {
			return status.Error(codes.AlreadyExists, inUse.Error())
		}
		return status.Errorf(codes.Unavailable, "add node to the cluster: %v", err)
	}
	if key, ok := s.KEK.Transferable(); ok {
		resp.Kek = key
	}
	resp.KekFingerprint = s.KEKFingerprint
	s.fillVoters(resp)
	return nil
}

func (s *Service) fillVoters(resp *pb.JoinResponse) {
	members, _, err := s.Node.Members()
	if err != nil {
		return
	}
	for _, m := range members {
		if m.Voter {
			resp.Voters = append(resp.Voters, &pb.NodeInfo{Id: m.ID, AdvertiseAddr: m.Address, Role: pb.NodeInfo_ROLE_VOTER})
		}
	}
}

func (s *Service) enrollProbe(ctx context.Context, info *pb.NodeInfo, issued clusterpki.Issued, resp *pb.JoinResponse) error {
	s.fillVoters(resp)
	stored, err := s.State.CommandLevel(ctx)
	if err != nil {
		return status.Errorf(codes.Unavailable, "read command level: %v", err)
	}
	if cluster.EffectiveCommandLevel(stored) < cluster.ProbeCommandLevel {
		s.Log.Warn("probe joined before cluster command level reached 10; probe registration deferred", "node_id", issued.Identity.NodeID)
		return nil
	}
	// Role, ID and owner tenant always come from the redeemed join token identity.
	cmd := cluster.NewRegisterProbe(uuid.NewString(), store.Node{
		ID:            issued.Identity.NodeID,
		Name:          info.GetName(),
		Role:          store.NodeRoleProbe,
		OwnerTenantID: issued.Identity.TenantID,
		Incarnation:   info.GetIncarnation(),
		Region:        info.GetRegion(),
		Labels:        info.GetLabels(),
		Capabilities:  info.GetCapabilities(),
		Version:       info.GetVersion(),
	})
	res, err := s.Node.Apply(ctx, cmd)
	if err == nil && res.Err != nil {
		err = res.Err
	}
	if err != nil {
		var cmdErr *cluster.CommandError
		if errors.As(err, &cmdErr) && cmdErr.Code == cluster.CodeNotEnabled {
			s.Log.Warn("register probe not enabled yet", "node_id", issued.Identity.NodeID, "err", err)
			return nil
		}
		return status.Errorf(codes.Unavailable, "register probe: %v", err)
	}
	return nil
}

// upgradeRequiredText is part of the FailedPrecondition message of a join
// rejected for the command level. The joining client treats it as permanent
// (permanentJoinError).
const upgradeRequiredText = "upgrade the binary"

// checkJoinLevel rejects a joining voter whose binary supports a lower command
// version than the cluster requires (ADR 0018). A joiner that does not report
// a version counts as the base level.
func (s *Service) checkJoinLevel(ctx context.Context, info *pb.NodeInfo) error {
	stored, err := s.State.CommandLevel(ctx)
	if err != nil {
		return status.Errorf(codes.Unavailable, "read command level: %v", err)
	}
	level := cluster.EffectiveCommandLevel(stored)
	version := info.GetMaxCommandVersion()
	if version == 0 {
		version = cluster.BaseCommandLevel
	}
	if version < level {
		return status.Errorf(codes.FailedPrecondition,
			"this binary supports command version %d, the cluster requires %d: %s before joining (ADR 0018)",
			version, level, upgradeRequiredText)
	}
	return nil
}

// updateAddress changes the address of the calling voter in the Raft
// configuration; voters keep their vote (Manager.AddVoter).
func (s *Service) updateAddress(ctx context.Context, peer pki.Identity, info *pb.NodeInfo) (*pb.JoinResponse, error) {
	if peer.Role != pki.RoleVoter || peer.NodeID != info.GetId() {
		return nil, status.Error(codes.PermissionDenied, "a node can only change its own address")
	}
	if err := s.stillMember(ctx, peer); err != nil {
		return nil, err
	}
	if host, port, err := net.SplitHostPort(info.GetAdvertiseAddr()); err != nil || host == "" || port == "" {
		return nil, status.Error(codes.InvalidArgument, "voter address must be host:port")
	}
	if err := s.Manager.AddVoter(ctx, peer.NodeID, info.GetAdvertiseAddr()); err != nil {
		var inUse *AddressInUseError
		if errors.As(err, &inUse) {
			return nil, status.Error(codes.AlreadyExists, inUse.Error())
		}
		return nil, status.Errorf(codes.Unavailable, "update address: %v", err)
	}
	return &pb.JoinResponse{ClusterId: peer.ClusterID}, nil
}

const errNoLeaderAvailable = "no leader available, retry"

func (s *Service) forwardJoin(ctx context.Context, req *pb.JoinRequest) (*pb.JoinResponse, error) {
	if req.GetTokenId() == "" {
		return nil, status.Error(codes.PermissionDenied, "join token required")
	}
	if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get(forwardedKey)) > 0 {
		return nil, status.Error(codes.Unavailable, errNoLeaderAvailable)
	}
	addr, _ := s.Node.Leader()
	if addr == "" || s.DialLeader == nil {
		return nil, status.Error(codes.Unavailable, errNoLeaderAvailable)
	}
	client, done, err := s.DialLeader(addr)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "connect to leader: %v", err)
	}
	defer done()
	return client.Join(metadata.AppendToOutgoingContext(ctx, forwardedKey, "1"), req)
}

// RenewCertificate issues a new certificate with the caller's identity
// (FA-PKI-03). It runs on the leader only and re-checks membership and
// revocation against the state, because the TLS handshake used the cached
// revocation list. Probe renewals sent to a follower are forwarded once to the
// leader; voter callers receive FailedPrecondition so they dial the leader directly.
func (s *Service) RenewCertificate(ctx context.Context, req *pb.RenewCertificateRequest) (*pb.RenewCertificateResponse, error) {
	peer, ok := clusternet.Peer(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "client certificate required")
	}
	target, current := peer, clusternet.PeerCertificate(ctx)
	if fwdID := req.GetForwardNodeId(); fwdID != "" {
		if peer.Role != pki.RoleVoter {
			return nil, status.Error(codes.PermissionDenied, "only voters may forward certificate renewals")
		}
		if !s.Node.IsLeader() {
			addr, _ := s.Node.Leader()
			return nil, status.Errorf(codes.FailedPrecondition, errNotLeaderFormat, addr)
		}
		if err := s.stillMember(ctx, peer); err != nil {
			return nil, err
		}
		target = pki.Identity{
			ClusterID: peer.ClusterID,
			Role:      pki.RoleProbe,
			NodeID:    fwdID,
			TenantID:  req.GetForwardTenantId(),
		}
		// The voter has verified the probe's certificate; Authority.Renew
		// checks it against the CAs once more.
		current = nil
		if der := req.GetForwardCertificateDer(); len(der) > 0 {
			var err error
			if current, err = x509.ParseCertificate(der); err != nil {
				return nil, status.Error(codes.InvalidArgument, "invalid forwarded certificate")
			}
		}
	} else if !s.Node.IsLeader() {
		if peer.Role == pki.RoleProbe {
			return s.forwardRenew(ctx, peer, req)
		}
		addr, _ := s.Node.Leader()
		return nil, status.Errorf(codes.FailedPrecondition, errNotLeaderFormat, addr)
	}
	if err := s.stillMember(ctx, target); err != nil {
		return nil, err
	}
	if !s.allowRenew(ctx, target.NodeID) {
		return nil, status.Error(codes.ResourceExhausted, "certificate renewal rate limit exceeded")
	}
	issued, err := s.Authority.Renew(ctx, target, current, req.GetCsrDer())
	if errors.Is(err, clusterpki.ErrRenewalLimitExceeded) {
		return nil, status.Error(codes.ResourceExhausted, err.Error())
	}
	if errors.Is(err, clusterpki.ErrUntrustedLeaf) {
		s.Log.Warn("certificate renewal rejected during the CA rotation", "node_id", target.NodeID)
		return nil, status.Error(codes.PermissionDenied, err.Error())
	}
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	// Re-check membership/revocation after issuing so a concurrent removal
	// cannot leave an unrevoked freshly issued certificate (audit #143).
	if err := s.stillMember(ctx, target); err != nil {
		if revErr := s.Authority.Revoke(ctx, issued.Leaf); revErr != nil {
			s.Log.Warn("revoking certificate issued during removal race failed", "node_id", target.NodeID, "err", revErr)
		}
		return nil, err
	}
	return &pb.RenewCertificateResponse{CertificateChainDer: issued.ChainDER, CaBundleDer: issued.BundleDER}, nil
}

func (s *Service) forwardRenew(ctx context.Context, peer pki.Identity, req *pb.RenewCertificateRequest) (*pb.RenewCertificateResponse, error) {
	if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get(forwardedKey)) > 0 {
		return nil, status.Error(codes.Unavailable, errNoLeaderAvailable)
	}
	addr, _ := s.Node.Leader()
	if addr == "" || s.DialLeader == nil {
		return nil, status.Error(codes.Unavailable, errNoLeaderAvailable)
	}
	client, done, err := s.DialLeader(addr)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "connect to leader: %v", err)
	}
	defer done()
	var current []byte
	if c := clusternet.PeerCertificate(ctx); c != nil {
		current = c.Raw
	}
	return client.RenewCertificate(metadata.AppendToOutgoingContext(ctx, forwardedKey, "1"), &pb.RenewCertificateRequest{
		ForwardCertificateDer: current,
		CsrDer:                req.GetCsrDer(),
		ForwardNodeId:         peer.NodeID,
		ForwardTenantId:       peer.TenantID,
	})
}

func (s *Service) stillMember(ctx context.Context, peer pki.Identity) error {
	revoked, err := s.State.ListRevokedNodes(ctx)
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	for _, r := range revoked {
		if r.NodeID == peer.NodeID {
			return status.Error(codes.PermissionDenied, "node was removed from the cluster")
		}
	}
	switch peer.Role {
	case pki.RoleProbe:
		return s.stillProbeMember(ctx, peer)
	case pki.RoleVoter:
		return s.stillVoterMember(peer.NodeID)
	default:
		return status.Error(codes.PermissionDenied, "unknown node role")
	}
}

func (s *Service) stillProbeMember(ctx context.Context, peer pki.Identity) error {
	stored, err := s.State.CommandLevel(ctx)
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	if cluster.EffectiveCommandLevel(stored) < cluster.ProbeCommandLevel {
		return nil
	}
	nodes, err := s.State.ListNodes(ctx)
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	for _, n := range nodes {
		if n.ID == peer.NodeID && n.Role == store.NodeRoleProbe && n.OwnerTenantID == peer.TenantID {
			return nil
		}
	}
	return status.Error(codes.PermissionDenied, "probe is not registered in the cluster")
}

func (s *Service) stillVoterMember(nodeID string) error {
	members, _, err := s.Node.Members()
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	for _, m := range members {
		if m.ID == nodeID {
			return nil
		}
	}
	return status.Error(codes.PermissionDenied, "node is not a member of the cluster")
}

// GetStatus reports this node's Raft state (ADR 0012 A3/A9).
func (s *Service) GetStatus(ctx context.Context, _ *pb.GetStatusRequest) (*pb.GetStatusResponse, error) {
	st := s.Node.Status()
	var sc selfcheck.Status
	if s.SelfCheck != nil {
		sc = s.SelfCheck()
	}
	out := &pb.GetStatusResponse{
		NodeId: st.NodeID, RaftState: st.RaftState, AppliedIndex: st.AppliedIndex, CommitIndex: st.CommitIndex,
		LastLogIndex: st.LastLogIndex, LastContactMs: st.LastContactMs, LeaderId: st.LeaderID,
		LeaderAddress: st.LeaderAddress, WallClockUnixMs: s.now().UnixMilli(),
		SelfCheckConfigured: sc.Configured, SelfCheckFailed: sc.Failed, SelfCheckAtMs: sc.AtMs,
		SsrfProtection: proto.Bool(s.SSRFProtection), KekFingerprints: s.KEKFingerprints,
	}
	s.Own.fill(out)
	if s.Own.MetricsImportPending != nil {
		out.MetricsImportPending = s.Own.MetricsImportPending(ctx)
	}
	return out, nil
}

// fill sets the ADR 0025 fields of the answer from the functions that are set.
func (o OwnSignals) fill(out *pb.GetStatusResponse) {
	if o.Incarnation != nil {
		out.Incarnation = o.Incarnation()
	}
	if o.DiskFreeRatio != nil {
		out.DiskFreeRatio = o.DiskFreeRatio()
	}
	if o.WALBytes != nil {
		out.StateWalBytes, out.MetricsWalBytes = o.WALBytes()
	}
	if o.CertNotAfter != nil {
		if t := o.CertNotAfter(); !t.IsZero() {
			out.CertNotAfterMs = t.UnixMilli()
		}
	}
	if o.ClusterTrust != nil {
		t := o.ClusterTrust()
		out.CertIssuerFingerprint, out.CertSerial, out.TrustBundleFingerprints = t.Issuer, t.Serial, t.Bundle
	}
	if o.ReplicationLagMs != nil {
		out.ReplicationLagMs = o.ReplicationLagMs()
	}
	if o.Checkpoint != nil {
		out.FingerprintIndex, out.Fingerprint = o.Checkpoint()
	}
	if o.ProbeSessions != nil {
		out.ProbeSessions = o.ProbeSessions()
	}
}

func (s *Service) now() time.Time {
	if s.Clock == nil {
		return time.Now()
	}
	return s.Clock()
}

// RemoveNode removes a member on the leader for a follower that forwards a
// platform admin's request (FA-CLU-08). The follower has authorized the
// admin; requested_by is for the log only. It only calls removeLocal: a
// follower answers FAILED_PRECONDITION and never forwards again.
func (s *Service) RemoveNode(ctx context.Context, req *pb.RemoveNodeRequest) (*pb.RemoveNodeResponse, error) {
	peer, ok := clusternet.Peer(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "client certificate required")
	}
	nodeID := req.GetNodeId()
	if nodeID == "" {
		return nil, status.Error(codes.InvalidArgument, "node ID is required")
	}
	if !s.Node.IsLeader() {
		_, leaderID := s.Node.Leader()
		return nil, status.Errorf(codes.FailedPrecondition, errNotLeaderFormat, leaderID)
	}
	if err := s.stillMember(ctx, peer); err != nil {
		return nil, err
	}
	s.Log.Info("cluster node removal forwarded", "node_id", nodeID, "requested_by", req.GetRequestedBy())

	actor := req.GetActor()
	if actor == nil && req.GetRequestedBy() != "" {
		actor = userActor(req.GetRequestedBy())
	}
	removal, err := s.Manager.removeLocal(ctx, nodeID, actor)
	var code string
	switch {
	case err == nil:
		if removal.VotersLeft < 0 || removal.VotersLeft > math.MaxInt32 {
			return nil, status.Errorf(codes.Internal, "voter count %d out of range", removal.VotersLeft)
		}
		return &pb.RemoveNodeResponse{VotersLeft: int32(removal.VotersLeft), Warning: removal.Warning}, nil
	case errors.Is(err, ErrNotLeader):
		// Leadership moved between the check and the removal.
		_, leaderID := s.Node.Leader()
		return nil, status.Errorf(codes.FailedPrecondition, errNotLeaderFormat, leaderID)
	case errors.Is(err, ErrUnknownNode):
		code = "unknown_node"
	case errors.Is(err, ErrRemoveLeader):
		code = "remove_leader"
	case errors.Is(err, ErrLastVoter):
		code = "last_voter"
	default:
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return &pb.RemoveNodeResponse{ErrorCode: code, ErrorMessage: err.Error()}, nil
}

// renewTimeout bounds one renewal call to the leader.
const renewTimeout = 15 * time.Second
