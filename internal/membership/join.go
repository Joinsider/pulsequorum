// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"crypto"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

// JoinOptions describe a node joining an existing cluster.
type JoinOptions struct {
	Seeds        []string
	Token        string
	NodeID       string
	Name         string
	Role         pki.Role // defaults to RoleVoter
	Address      string
	Region       string
	Labels       map[string]string
	Capabilities []string
	Version      string
	Incarnation  string
	// MaxCommandVersion is announced to the cluster at join (ADR 0018). Zero
	// means cluster.CommandVersion; tests override it.
	MaxCommandVersion uint32
	Cert              *clusterpki.NodeCert
	Log               *slog.Logger
	// Clock is the wall clock of the joining node; nil means time.Now (ADR 0020).
	Clock func() time.Time
	// ExpectPrivate, when non-nil, requires the issued probe certificate to
	// match the local PROBE_MODE tenant binding before installation (ADR 0049).
	ExpectPrivate *bool
}

// Joined is the result of a successful join.
type Joined struct {
	ClusterID string
	// KEK is the cluster's generated master key, if it uses one (ADR 0011
	// option B); empty if the cluster uses an external key or for probes.
	KEK            []byte
	KEKFingerprint string
	// Voters holds the advertise addresses of current cluster voters.
	Voters []string
}

// Permanent join errors: retrying with the same token cannot succeed.
var (
	ErrJoinRejected = errors.New("join rejected")
)

// Join enrolls this node as voter through one of the seeds (FA-CLU-03). It
// trusts only a server whose CA matches the fingerprint in the token and
// retries with backoff and jitter until ctx ends; a rejected token or an
// address conflict ends it at once.
func Join(ctx context.Context, opts JoinOptions) (Joined, error) {
	wantRole := opts.Role
	if wantRole == "" {
		wantRole = pki.RoleVoter
	}
	pbRole := pb.NodeInfo_ROLE_VOTER
	if wantRole == pki.RoleProbe {
		pbRole = pb.NodeInfo_ROLE_PROBE
	}
	tok, err := pki.ParseJoinToken(opts.Token)
	if err != nil {
		return Joined{}, fmt.Errorf("%w: %w", ErrJoinRejected, err)
	}
	maxVersion := opts.MaxCommandVersion
	if maxVersion == 0 {
		maxVersion = cluster.CommandVersion
	}
	req := &pb.JoinRequest{
		TokenId: tok.ID, TokenSecret: tok.Secret,
		Node: &pb.NodeInfo{
			Id: opts.NodeID, Name: opts.Name, Role: pbRole, AdvertiseAddr: opts.Address,
			Region: opts.Region, Labels: opts.Labels, Capabilities: opts.Capabilities,
			Version: opts.Version, Incarnation: opts.Incarnation, MaxCommandVersion: maxVersion,
		},
	}
	// The key follows the algorithm of the CA pinned in the token (ADR 0048, 2).
	// The fingerprint fixes the CA key, so one node key serves all attempts.
	var key crypto.Signer
	addCSR := func(ca *x509.Certificate) error {
		if key != nil {
			return nil
		}
		alg, err := pki.AlgorithmOf(ca.PublicKey)
		if err != nil {
			return fmt.Errorf("%w: cluster CA: %w", ErrJoinRejected, err)
		}
		k, csr, err := opts.Cert.NewCSR(alg)
		if err != nil {
			return err
		}
		key, req.CsrDer = k, csr
		return nil
	}
	backoff := time.Second
	for attempt := 0; ; attempt++ {
		seed := opts.Seeds[attempt%len(opts.Seeds)]
		resp, pinned, err := joinOnce(ctx, seed, tok.Fingerprint, req, addCSR)
		if err == nil {
			if err := install(opts, wantRole, key, resp, pinned); err != nil {
				return Joined{}, err
			}
			var voters []string
			for _, v := range resp.GetVoters() {
				if addr := v.GetAdvertiseAddr(); addr != "" {
					voters = append(voters, addr)
				}
			}
			return Joined{
				ClusterID:      resp.GetClusterId(),
				KEK:            resp.GetKek(),
				KEKFingerprint: resp.GetKekFingerprint(),
				Voters:         voters,
			}, nil
		}
		if errors.Is(err, ErrJoinRejected) {
			return Joined{}, err
		}
		if permanentJoinError(err) {
			return Joined{}, fmt.Errorf("%w by %s: %s", ErrJoinRejected, seed, status.Convert(err).Message())
		}
		opts.Log.Warn("join attempt failed, retrying", "seed", seed, "err", err)
		select {
		case <-ctx.Done():
			return Joined{}, fmt.Errorf("join: %w", ctx.Err())
		case <-time.After(backoff/2 + rand.N(backoff/2+1)): //nolint:gosec // G404: jitter, not security
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// permanentJoinError reports whether retrying the same join cannot succeed: a
// rejected token, an address conflict, an invalid request, or a binary too old
// for the cluster's command level (ADR 0018). Other FailedPrecondition errors,
// such as "not the leader", are retried.
func permanentJoinError(err error) bool {
	switch status.Code(err) {
	case codes.PermissionDenied, codes.AlreadyExists, codes.InvalidArgument:
		return true
	case codes.FailedPrecondition:
		return strings.Contains(status.Convert(err).Message(), upgradeRequiredText)
	}
	return false
}

// joinOnce asks one seed. addCSR completes req once the handshake has shown the
// pinned cluster CA.
func joinOnce(ctx context.Context, seed, fingerprint string, req *pb.JoinRequest, addCSR func(ca *x509.Certificate) error) (*pb.JoinResponse, *x509.Certificate, error) {
	var pinned atomic.Pointer[x509.Certificate]
	conn, err := grpc.NewClient(seed, grpc.WithTransportCredentials(credentials.NewTLS(pki.JoinClientConfig(fingerprint, &pinned))))
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = conn.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := pb.NewClusterServiceClient(conn)
	// This call exists for its handshake, which reveals the CA. Nodes without a
	// certificate get no status, so the error matters only without a handshake.
	_, err = client.GetStatus(callCtx, &pb.GetStatusRequest{})
	ca := pinned.Load()
	if ca == nil {
		return nil, nil, fmt.Errorf("connect to the seed: %w", err)
	}
	if err := addCSR(ca); err != nil {
		return nil, nil, err
	}
	resp, err := client.Join(callCtx, req)
	if err != nil {
		return nil, nil, err
	}
	return resp, pinned.Load(), nil
}

// install checks what the cluster sent before storing it: the chain must end
// in the pinned CA and carry this node's identity and expected role.
func install(opts JoinOptions, wantRole pki.Role, key crypto.Signer, resp *pb.JoinResponse, pinned *x509.Certificate) error {
	if pinned == nil || len(resp.GetCertificateChainDer()) < 2 {
		return errors.New("join: incomplete certificate from the cluster")
	}
	ca, err := x509.ParseCertificate(resp.GetCertificateChainDer()[1])
	if err != nil || pki.Fingerprint(ca) != pki.Fingerprint(pinned) {
		return errors.New("join: certificate is not issued by the pinned cluster CA")
	}
	leaf, err := x509.ParseCertificate(resp.GetCertificateChainDer()[0])
	if err != nil {
		return fmt.Errorf("join: %w", err)
	}
	v := pki.Verifier{ClusterID: resp.GetClusterId(), Roots: func() []*x509.Certificate { return []*x509.Certificate{ca} }, Now: opts.Clock}
	id, err := v.Verify([]*x509.Certificate{leaf}, x509.ExtKeyUsageClientAuth)
	if err != nil {
		return fmt.Errorf("join: %w", err)
	}
	if id.NodeID != opts.NodeID || id.Role != wantRole {
		return fmt.Errorf("join: certificate is for %s/%s, not this %s", id.Role, id.NodeID, wantRole)
	}
	if opts.ExpectPrivate != nil && (id.TenantID != "") != *opts.ExpectPrivate {
		return fmt.Errorf("%w: certificate tenant binding (private=%t) does not match local PROBE_MODE (private=%t)",
			ErrJoinRejected, id.TenantID != "", *opts.ExpectPrivate)
	}
	// Install also checks that the certificate belongs to this node's key.
	return opts.Cert.Install(key, clusterpki.Issued{
		Identity: id, Leaf: leaf, ChainDER: resp.GetCertificateChainDer(), BundleDER: resp.GetCaBundleDer(),
	})
}

// RenewViaLeader returns an IssueFunc that renews this node's certificate
// through RenewCertificate on the leader (followers, FA-PKI-03).
func RenewViaLeader(leader func() string, dial func(address string) (pb.ClusterServiceClient, func(), error)) clusterpki.IssueFunc {
	return func(ctx context.Context, csr []byte) (clusterpki.Issued, error) {
		addr := leader()
		if addr == "" {
			return clusterpki.Issued{}, errors.New("no leader known")
		}
		client, done, err := dial(addr)
		if err != nil {
			return clusterpki.Issued{}, err
		}
		defer done()
		callCtx, cancel := context.WithTimeout(ctx, renewTimeout)
		defer cancel()
		resp, err := client.RenewCertificate(callCtx, &pb.RenewCertificateRequest{CsrDer: csr})
		if err != nil {
			return clusterpki.Issued{}, err
		}
		return clusterpki.Issued{ChainDER: resp.GetCertificateChainDer(), BundleDER: resp.GetCaBundleDer()}, nil
	}
}
