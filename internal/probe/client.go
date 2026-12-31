// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probe

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/joinsider/pulsequorum/internal/backoff"
	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	"github.com/joinsider/pulsequorum/internal/membership"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

const (
	probeProtocolVersion        = 1
	defaultSessionTimeout       = 15 * time.Second
	defaultConnectTimeout       = 5 * time.Second
	defaultMinBackoff           = 1 * time.Second
	defaultMaxBackoff           = 30 * time.Second
	defaultMaxUploadWindow      = 4
	defaultUploadBatchSize      = 500
	maxUploadBatchBytes         = 3 << 20
	defaultRenewalCheckInterval = time.Hour
	defaultMaxSessionAge        = time.Hour
	renewCallTimeout            = 15 * time.Second
	// defaultReissueInterval bounds how often the probe follows a changed CA or
	// bundle: voters that lag behind each other report different ones.
	defaultReissueInterval = 10 * time.Second
)

// ErrCertRejected is returned when the cluster permanently rejects the probe's
// certificate (revoked or foreign CA) and the probe must exit and re-join.
var ErrCertRejected = errors.New("probe certificate rejected by cluster; re-join required")

// MonitorSync receives the current set of monitors assigned to the probe.
type MonitorSync interface {
	Sync(monitors []store.Monitor)
}

// UploadMetricsStore reads buffered heartbeats for upload.
type UploadMetricsStore interface {
	HeartbeatsAfter(ctx context.Context, nodeID, incarnation string, afterSeq, untilSeq uint64, limit int) ([]store.Heartbeat, bool, error)
}

// ClientOptions configure a probe Client.
type ClientOptions struct {
	NodeID       string
	Name         string
	Region       string
	Labels       map[string]string
	Capabilities []string
	Version      string
	Cert         *clusterpki.NodeCert
	Voters       *VoterList
	// Revoked holds the voters removed from the cluster; nil keeps them in
	// memory only.
	Revoked *RevokedVoters
	Buffer  *Buffer
	Metrics UploadMetricsStore
	Sync    MonitorSync
	Policy  *Policy
	// LearnedPolicy restricts dial-time connections (post-DNS) to voter
	// addresses that were not explicitly configured in CLUSTER_SEEDS (ADR 0049).
	LearnedPolicy  checker.AddressPolicy
	SessionTimeout time.Duration
	// MaxSessionAge is how long a session may stay with one voter while there
	// are others; zero means 1 h. Only another voter tells the probe that this
	// one was removed (ADR 0049).
	MaxSessionAge        time.Duration
	ConnectTimeout       time.Duration
	BackoffMin           time.Duration
	BackoffMax           time.Duration
	MaxUploadWindow      int
	UploadBatchSize      int
	RenewalCheckInterval time.Duration
	// ReissueInterval is the minimum time between two renewals because of a
	// changed CA or trust bundle; zero means 10 s.
	ReissueInterval time.Duration
	Dial            func(ctx context.Context, addr string) (*grpc.ClientConn, error)
	RandIntN        func(int64) int64
	Clock           func() time.Time
	Log             *slog.Logger
}

type assignedMonitor struct {
	proto *pb.ProbeMonitor
	store store.Monitor
}

// Client manages the probe's outbound mTLS connection to a voter, subscribes
// to monitor assignments, handles failover, renews certificates and CA bundles,
// and uploads buffered and live heartbeats.
type Client struct {
	opts ClientOptions
	log  *slog.Logger
	sec  clusternet.Security

	notifyCh chan struct{}
	ready    atomic.Bool

	assignMu sync.Mutex
	assigned map[string]assignedMonitor
	localRev uint64

	renewMu sync.Mutex
	// reissuedAt is the last renewal because of a changed CA; only the receive
	// loop of the session uses it.
	reissuedAt time.Time
	// caAlgorithm is the algorithm of the active CA as the voter last reported
	// it (a pb.CAAlgorithm).
	caAlgorithm atomic.Int32
}

const msgUploadStreamEnded = "heartbeat upload stream ended"

// NewClient constructs a probe Client.
func NewClient(opts ClientOptions) (*Client, error) {
	if err := validateClientOptions(opts); err != nil {
		return nil, err
	}
	opts = applyClientDefaults(opts)
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}

	verifier := &pki.Verifier{
		ClusterIDFunc: func() string {
			if leaf := opts.Cert.Leaf(); leaf != nil {
				if id, err := pki.IdentityOf(leaf); err == nil {
					return id.ClusterID
				}
			}
			return ""
		},
		Roots:       opts.Cert.Bundle,
		RevokedNode: opts.Revoked.RevokedNode,
		Accept: func(leaf *x509.Certificate) error {
			// Return ErrPeerRevoked (not ErrRevoked) so isCertRejected stays
			// false and the probe fails over to another voter.
			if opts.Revoked.RevokedSerial(pki.SerialString(leaf)) {
				return pki.ErrPeerRevoked
			}
			return nil
		},
		Now: opts.Clock,
	}
	return &Client{
		opts:     opts,
		log:      log,
		sec:      clusternet.Security{Holder: &opts.Cert.Holder, Verifier: verifier},
		notifyCh: make(chan struct{}, 1),
		assigned: make(map[string]assignedMonitor),
	}, nil
}

func validateClientOptions(opts ClientOptions) error {
	switch {
	case opts.NodeID == "":
		return errors.New("probe client: nodeID is required")
	case opts.Cert == nil:
		return errors.New("probe client: cert is required")
	case opts.Voters == nil:
		return errors.New("probe client: voters is required")
	case opts.Buffer == nil:
		return errors.New("probe client: buffer is required")
	case opts.Metrics == nil:
		return errors.New("probe client: metrics store is required")
	}
	return nil
}

func applyClientDefaults(opts ClientOptions) ClientOptions {
	if opts.SessionTimeout <= 0 {
		opts.SessionTimeout = defaultSessionTimeout
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = defaultConnectTimeout
	}
	if opts.BackoffMin <= 0 {
		opts.BackoffMin = defaultMinBackoff
	}
	if opts.BackoffMax <= 0 {
		opts.BackoffMax = defaultMaxBackoff
	}
	if opts.MaxUploadWindow <= 0 {
		opts.MaxUploadWindow = defaultMaxUploadWindow
	}
	if opts.UploadBatchSize <= 0 {
		opts.UploadBatchSize = defaultUploadBatchSize
	}
	if opts.RenewalCheckInterval <= 0 {
		opts.RenewalCheckInterval = defaultRenewalCheckInterval
	}
	if opts.ReissueInterval <= 0 {
		opts.ReissueInterval = defaultReissueInterval
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.MaxSessionAge <= 0 {
		opts.MaxSessionAge = defaultMaxSessionAge
	}
	if opts.Revoked == nil {
		opts.Revoked = &RevokedVoters{}
	}
	return opts
}

// Ready reports whether the probe has an active voter session and received its
// initial assignment snapshot.
func (c *Client) Ready() error {
	if c.ready.Load() {
		return nil
	}
	return errors.New("probe is not connected to a voter")
}

// NotifyNewHeartbeats wakes the upload loop after new heartbeats are stored.
// It is non-blocking and safe to pass to HeartbeatWriter.SetOnStored.
func (c *Client) NotifyNewHeartbeats(_ []store.Heartbeat) {
	select {
	case c.notifyCh <- struct{}{}:
	default:
	}
}

func (c *Client) now() time.Time {
	return c.opts.Clock()
}

func (c *Client) dial(ctx context.Context, addr string) (*grpc.ClientConn, error) {
	if c.opts.Dial != nil {
		return c.opts.Dial(ctx, addr)
	}
	var dialOpts []grpc.DialOption
	if c.opts.LearnedPolicy != nil && !c.opts.Voters.IsSeed(addr) {
		d := &checker.Dialer{Policy: c.opts.LearnedPolicy}
		dialOpts = append(dialOpts, grpc.WithContextDialer(func(dialCtx context.Context, target string) (net.Conn, error) {
			return d.DialContext(dialCtx, "tcp", target)
		}))
	}
	return clusternet.DialProbe(addr, c.sec, dialOpts...)
}

// Run maintains a probe session across voter failovers until ctx is cancelled
// or the cluster permanently rejects the probe certificate (ErrCertRejected).
func (c *Client) Run(ctx context.Context) error {
	bo := backoff.FullJitter(c.opts.BackoffMin, c.opts.BackoffMax, c.opts.RandIntN)
	var st runRoundState

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		candidates := c.opts.Voters.Candidates()
		if len(candidates) == 0 {
			if !backoff.Sleep(ctx, bo.Wait()) {
				return ctx.Err()
			}
			continue
		}

		addr := candidates[st.idx%len(candidates)]
		st.idx++

		established, err := c.runSession(ctx, addr)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := c.afterSessionAttempt(ctx, bo, &st, addr, len(candidates), established, err); err != nil {
			return err
		}
	}
}

type runRoundState struct {
	idx           int
	roundAttempts int
	roundRejected int
}

func (c *Client) afterSessionAttempt(ctx context.Context, bo *backoff.Backoff, st *runRoundState, addr string, numCandidates int, established bool, err error) error {
	if established {
		bo.Reset()
		st.roundAttempts = 0
		st.roundRejected = 0
		if isCertRejected(err) {
			st.roundRejected = 1
			st.roundAttempts = 1
			if numCandidates <= 1 {
				c.log.Error("probe certificate rejected by cluster; re-join required", "voter", addr, "err", err)
				return ErrCertRejected
			}
		}
		c.log.Info("probe session ended, reconnecting", "voter", addr, "err", err)
		return nil
	}

	st.roundAttempts++
	if isCertRejected(err) {
		st.roundRejected++
	}
	c.log.Warn("connecting to voter failed", "voter", addr, "err", err)

	if st.roundAttempts < numCandidates {
		return nil
	}
	if st.roundRejected > numCandidates/2 {
		c.log.Error("probe certificate rejected by a quorum of candidate voters; re-join required", "err", err)
		return ErrCertRejected
	}
	st.roundAttempts = 0
	st.roundRejected = 0
	delay := bo.Wait()
	c.log.Debug("all candidate voters failed, backing off", "delay", delay)
	if !backoff.Sleep(ctx, delay) {
		return ctx.Err()
	}
	return nil
}

func (c *Client) runSession(ctx context.Context, addr string) (bool, error) {
	dialCtx, dialCancel := context.WithTimeout(ctx, c.opts.ConnectTimeout)
	conn, err := c.dial(dialCtx, addr)
	dialCancel()
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	// Watchdog enforces ConnectTimeout until the first response, then SessionTimeout.
	var firstReceived atomic.Bool
	watchdog := time.NewTimer(c.opts.ConnectTimeout)
	defer watchdog.Stop()

	watchDone := make(chan struct{})
	defer close(watchDone)
	go c.watchSessionTimeout(sessCtx, addr, conn, watchdog, &firstReceived, watchDone, sessCancel)

	req := c.buildSubscribeRequest(sessCtx)
	client := pb.NewProbeServiceClient(conn)
	stream, err := client.Subscribe(sessCtx, req)
	if err != nil {
		return false, err
	}

	var sessWg sync.WaitGroup
	defer func() {
		c.ready.Store(false)
		sessCancel()
		_ = conn.Close()
		sessWg.Wait()
	}()

	// Only the stream context carries the certificate of the voter.
	voter := peerLeaf(stream.Context())
	expires := c.sessionExpiry()
	established := false
	for {
		resp, err := stream.Recv()
		if err != nil {
			return established, nilIfEOF(err)
		}

		firstReceived.Store(true)
		resetTimer(watchdog, c.opts.SessionTimeout)

		if !established {
			established = true
			c.ready.Store(true)
			voterPos := resp.GetStreamPosition().GetSeq()
			sessWg.Go(func() { c.runUploadLoop(sessCtx, client, voterPos, sessCancel) })
			sessWg.Go(func() { c.runRenewalLoop(sessCtx, conn) })
		}

		if c.handleSubscribeResponse(sessCtx, conn, resp) {
			return established, errCertChanged
		}
		if c.opts.Revoked.leafRevoked(voter) {
			return established, pki.ErrPeerRevoked
		}
		if !c.now().Before(expires) && len(c.opts.Voters.Candidates()) > 1 {
			return established, errSessionAge
		}
	}
}

func (c *Client) buildSubscribeRequest(ctx context.Context) *pb.SubscribeRequest {
	req := &pb.SubscribeRequest{
		Capabilities:            slices.Clone(c.opts.Capabilities),
		Version:                 c.opts.Version,
		KnownRevision:           c.currentRevision(),
		ProtocolVersion:         probeProtocolVersion,
		Incarnation:             c.opts.Buffer.incarnation,
		Name:                    c.opts.Name,
		Region:                  c.opts.Region,
		Labels:                  maps.Clone(c.opts.Labels),
		WallClockUnixMs:         c.now().UnixMilli(),
		CertIssuerFingerprint:   c.opts.Cert.IssuerFingerprint(),
		TrustBundleFingerprints: c.opts.Cert.BundleFingerprints(),
	}
	if leaf := c.opts.Cert.Leaf(); leaf != nil {
		req.CertNotAfterMs = leaf.NotAfter.UnixMilli()
	}
	if st, err := c.opts.Buffer.Status(ctx); err == nil {
		req.Buffer = st
	}
	return req
}

func (c *Client) currentRevision() uint64 {
	c.assignMu.Lock()
	defer c.assignMu.Unlock()
	return c.localRev
}

// errCertChanged ends a session on purpose: the next one uses the certificate
// of the new CA and reports it to the voter (ADR 0039, 6).
var errCertChanged = errors.New("the certificate follows a changed cluster CA")

// errSessionAge ends a session so that the probe also hears from another voter.
var errSessionAge = errors.New("switching to another voter after the maximum session age")

// sessionExpiry adds up to a tenth of the age, so that probes do not all switch
// at once.
func (c *Client) sessionExpiry() time.Time {
	age, random := c.opts.MaxSessionAge, c.opts.RandIntN
	if random == nil {
		random = rand.Int64N
	}
	return c.now().Add(age + time.Duration(random(int64(age/10)+1)))
}

// handleSubscribeResponse applies a response and reports whether the session
// must be opened again.
func (c *Client) handleSubscribeResponse(ctx context.Context, conn *grpc.ClientConn, resp *pb.SubscribeResponse) bool {
	if voters := resp.GetVoters(); len(voters) > 0 {
		if err := c.opts.Voters.Update(voters); err != nil {
			c.log.Warn("updating learned voters failed", "err", err)
		}
	}
	if revoked := resp.GetRevokedVoters(); len(revoked) > 0 {
		if err := c.opts.Revoked.Add(revoked, c.now()); err != nil {
			c.log.Warn("storing removed voters failed", "err", err)
		}
	}
	if certs := resp.GetRevokedCerts(); len(certs) > 0 {
		if err := c.opts.Revoked.AddCerts(certs, c.now()); err != nil {
			c.log.Warn("storing revoked certificates failed", "err", err)
		}
	}
	c.applyAssignment(resp)
	return c.maybeRenew(ctx, conn, resp)
}

func (c *Client) applyAssignment(resp *pb.SubscribeResponse) {
	if !resp.GetFullSnapshot() && len(resp.GetUpserts()) == 0 && len(resp.GetRemovedMonitorIds()) == 0 {
		return
	}

	probeTenant := c.probeTenantID()

	c.assignMu.Lock()
	defer c.assignMu.Unlock()

	if resp.GetFullSnapshot() {
		c.replaceAssignedLocked(probeTenant, resp.GetUpserts())
	} else {
		c.updateAssignedLocked(probeTenant, resp.GetRemovedMonitorIds(), resp.GetUpserts())
	}
	c.localRev++

	monitors, anySSRF := c.collectAssignedMonitorsLocked()
	// Enable remote SSRF before syncing new monitors; only relax it after Sync
	// cancels removed checks and only while at least one monitor remains assigned
	// so pausing/deleting the last monitor cannot lift protection in flight (audit #148).
	if c.opts.Policy != nil && anySSRF {
		c.opts.Policy.SetRemote(true)
	}
	if c.opts.Sync != nil {
		c.opts.Sync.Sync(monitors)
	}
	if c.opts.Policy != nil && len(monitors) > 0 && !anySSRF {
		c.opts.Policy.SetRemote(false)
	}
}

func (c *Client) replaceAssignedLocked(probeTenant string, upserts []*pb.ProbeMonitor) {
	next := make(map[string]assignedMonitor, len(upserts))
	for _, pm := range upserts {
		if !c.allowMonitor(probeTenant, pm) {
			continue
		}
		next[pm.GetId()] = c.nextAssignedMonitorLocked(pm)
	}
	c.assigned = next
}

func (c *Client) updateAssignedLocked(probeTenant string, removed []string, upserts []*pb.ProbeMonitor) {
	for _, id := range removed {
		delete(c.assigned, id)
	}
	for _, pm := range upserts {
		if !c.allowMonitor(probeTenant, pm) {
			continue
		}
		c.assigned[pm.GetId()] = c.nextAssignedMonitorLocked(pm)
	}
}

func (c *Client) nextAssignedMonitorLocked(pm *pb.ProbeMonitor) assignedMonitor {
	rev := uint64(1)
	if prev, ok := c.assigned[pm.GetId()]; ok {
		if probeMonitorEqual(prev.proto, pm) {
			rev = prev.store.Revision
		} else {
			rev = prev.store.Revision + 1
		}
	}
	return assignedMonitor{proto: pm, store: toStoreMonitor(pm, rev)}
}

func (c *Client) collectAssignedMonitorsLocked() ([]store.Monitor, bool) {
	monitors := make([]store.Monitor, 0, len(c.assigned))
	anySSRF := false
	for _, id := range slices.Sorted(maps.Keys(c.assigned)) {
		am := c.assigned[id]
		monitors = append(monitors, am.store)
		if am.proto.GetSsrfProtection() {
			anySSRF = true
		}
	}
	return monitors, anySSRF
}

// Defense-in-depth D6: a private probe discards monitors of other tenants.
func (c *Client) allowMonitor(probeTenant string, pm *pb.ProbeMonitor) bool {
	if pm == nil || pm.GetId() == "" {
		return false
	}
	if probeTenant != "" && pm.GetTenantId() != probeTenant {
		c.log.Error("discarded monitor belonging to another tenant",
			"probe_tenant", probeTenant, "monitor_tenant", pm.GetTenantId(), "monitor_id", pm.GetId())
		return false
	}
	return true
}

func (c *Client) probeTenantID() string {
	if c.opts.Cert == nil {
		return ""
	}
	leaf := c.opts.Cert.Leaf()
	if leaf == nil {
		return ""
	}
	id, err := pki.IdentityOf(leaf)
	if err != nil {
		return ""
	}
	return id.TenantID
}

// maybeRenew renews the certificate if it is due or the CAs changed. It returns
// true if the certificate now follows a changed CA or bundle.
func (c *Client) maybeRenew(ctx context.Context, conn *grpc.ClientConn, resp *pb.SubscribeResponse) bool {
	// A new CA or trust bundle needs a new certificate long before the current
	// one is due (ADR 0039, 6).
	force := false
	if alg := resp.GetActiveCaAlgorithm(); alg != pb.CAAlgorithm_CA_ALGORITHM_UNSPECIFIED {
		c.caAlgorithm.Store(int32(alg))
	}
	if activeCA := resp.GetActiveCaFingerprint(); activeCA != "" && activeCA != c.opts.Cert.IssuerFingerprint() {
		force = true
	}
	if remote := resp.GetTrustBundleFingerprints(); len(remote) > 0 {
		sorted := slices.Clone(remote)
		slices.Sort(sorted)
		force = force || !slices.Equal(slices.Compact(sorted), c.opts.Cert.BundleFingerprints())
	}
	force = force && c.now().Sub(c.reissuedAt) >= c.opts.ReissueInterval
	if !force && !c.opts.Cert.NeedsRenewal(c.now()) {
		return false
	}
	renewed := c.renewCert(ctx, conn, force)
	if force && renewed {
		c.reissuedAt = c.now()
	}
	return force && renewed
}

func (c *Client) runRenewalLoop(ctx context.Context, conn *grpc.ClientConn) {
	ticker := time.NewTicker(c.opts.RenewalCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if c.opts.Cert.NeedsRenewal(c.now()) {
				c.renewCert(ctx, conn, false)
			}
		}
	}
}

// renewCert renews the certificate if it is due, or in any case with force. It
// reports success.
func (c *Client) renewCert(ctx context.Context, conn *grpc.ClientConn, force bool) bool {
	if !c.renewMu.TryLock() {
		return false
	}
	defer c.renewMu.Unlock()

	issue := membership.RenewViaLeader(func() string { return "connected-voter" }, func(string) (pb.ClusterServiceClient, func(), error) {
		return pb.NewClusterServiceClient(conn), func() { /* connection is owned by runSession */ }, nil
	})
	callCtx, cancel := context.WithTimeout(ctx, renewCallTimeout)
	defer cancel()
	var err error
	if force {
		err = c.opts.Cert.Reissue(callCtx, c.nextAlgorithm, issue)
	} else {
		err = c.opts.Cert.Renew(callCtx, c.now(), c.nextAlgorithm, issue)
	}
	if err != nil {
		if ctx.Err() == nil {
			c.log.Warn("renewing probe certificate failed", "err", err)
		}
		return false
	}
	c.log.Info("probe certificate renewed")
	return true
}

// nextAlgorithm returns the algorithm of the next key: that of the active CA,
// or of the CA of the current certificate until a voter reported one.
func (c *Client) nextAlgorithm(ctx context.Context) (pki.Algorithm, error) {
	alg, err := clusterpki.AlgorithmFromProto(pb.CAAlgorithm(c.caAlgorithm.Load()))
	if err != nil || alg != "" {
		return alg, err
	}
	return c.opts.Cert.IssuerAlgorithm(ctx)
}

func (c *Client) runUploadLoop(ctx context.Context, client pb.ProbeServiceClient, voterPos uint64, cancelSession context.CancelFunc) {
	stream, err := client.UploadHeartbeats(ctx)
	if err != nil {
		c.abortUploadOnErr(ctx, cancelSession, "opening heartbeat upload stream failed", err)
		return
	}

	inflight := make(chan struct{}, c.opts.MaxUploadWindow)
	recvErr := make(chan error, 1)
	go c.receiveUploadAcks(ctx, stream, inflight, recvErr)

	sentUpTo, err := c.opts.Buffer.StartAfter(ctx, voterPos)
	if err != nil {
		c.abortUploadOnErr(ctx, cancelSession, "reading probe buffer start seq failed", err)
		return
	}

	lost := c.opts.Buffer.LostBelow()
	upload := &heartbeatUpload{
		stream:        stream,
		inflight:      inflight,
		recvErr:       recvErr,
		cancelSession: cancelSession,
		sentUpTo:      sentUpTo,
		lost:          lost,
		lostSent:      lost == 0 || voterPos >= lost-1,
	}

	for {
		if !c.uploadStep(ctx, upload) {
			return
		}
	}
}

// heartbeatUpload is the state of one heartbeat upload session: the stream,
// the in-flight window, the error channel of the ack receiver and the sequence
// cursor. It is owned by runUploadLoop and only used from that goroutine.
type heartbeatUpload struct {
	stream        pb.ProbeService_UploadHeartbeatsClient
	inflight      chan struct{}
	recvErr       chan error
	cancelSession context.CancelFunc
	sentUpTo      uint64
	lost          uint64
	lostSent      bool
}

// uploadStep runs one iteration of the upload loop: it sends the next batch of
// buffered heartbeats or waits for new ones. It reports whether the loop should
// continue; false means the session has ended and the loop must return.
func (c *Client) uploadStep(ctx context.Context, u *heartbeatUpload) bool {
	if !c.checkUploadAlive(ctx, u.recvErr, u.cancelSession) {
		return false
	}
	hbs, _, err := c.opts.Metrics.HeartbeatsAfter(ctx, c.opts.NodeID, c.opts.Buffer.incarnation, u.sentUpTo, 0, c.opts.UploadBatchSize)
	if err != nil {
		c.abortUploadOnErr(ctx, u.cancelSession, "reading buffered heartbeats failed", err)
		return false
	}
	if len(hbs) == 0 && u.lostSent {
		return c.waitForNewHeartbeats(ctx, u.recvErr, u.cancelSession)
	}
	if !c.acquireUploadSlot(ctx, u.inflight, u.recvErr, u.cancelSession) {
		return false
	}
	return c.sendUploadBatch(ctx, u.stream, hbs, u.lost, &u.lostSent, &u.sentUpTo, u.cancelSession)
}

func (c *Client) abortUploadOnErr(ctx context.Context, cancelSession context.CancelFunc, msg string, err error) {
	if ctx.Err() == nil {
		c.log.Warn(msg, "err", err)
		cancelSession()
	}
}

func (c *Client) receiveUploadAcks(ctx context.Context, stream pb.ProbeService_UploadHeartbeatsClient, inflight <-chan struct{}, recvErr chan<- error) {
	for {
		resp, err := stream.Recv()
		if err != nil {
			recvErr <- err
			return
		}
		select {
		case <-inflight:
		default:
		}
		if pos := resp.GetPersisted(); pos != nil {
			if err := c.opts.Buffer.RecordAck(ctx, pos.GetSeq()); err != nil && ctx.Err() == nil {
				c.log.Warn("recording heartbeat ack failed", "seq", pos.GetSeq(), "err", err)
			}
		}
	}
}

func (c *Client) checkUploadAlive(ctx context.Context, recvErr <-chan error, cancelSession context.CancelFunc) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case err := <-recvErr:
		c.abortUploadOnErr(ctx, cancelSession, msgUploadStreamEnded, err)
		return false
	default:
		return true
	}
}

func (c *Client) waitForNewHeartbeats(ctx context.Context, recvErr <-chan error, cancelSession context.CancelFunc) bool {
	select {
	case <-ctx.Done():
		return false
	case err := <-recvErr:
		c.abortUploadOnErr(ctx, cancelSession, msgUploadStreamEnded, err)
		return false
	case <-c.notifyCh:
		return true
	}
}

func (c *Client) acquireUploadSlot(ctx context.Context, inflight chan<- struct{}, recvErr <-chan error, cancelSession context.CancelFunc) bool {
	select {
	case inflight <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	case err := <-recvErr:
		c.abortUploadOnErr(ctx, cancelSession, msgUploadStreamEnded, err)
		return false
	}
}

func (c *Client) sendUploadBatch(ctx context.Context, stream pb.ProbeService_UploadHeartbeatsClient, hbs []store.Heartbeat, lost uint64, lostSent *bool, sentUpTo *uint64, cancelSession context.CancelFunc) bool {
	pbs := heartbeatsToPB(hbs)
	req := &pb.UploadHeartbeatsRequest{}
	used := 0
	if !*lostSent {
		req.LostBelow = lost
		used = proto.Size(req)
		*lostSent = true
	}
	end := 0
	for end < len(pbs) {
		sz := proto.Size(&pb.UploadHeartbeatsRequest{Heartbeats: []*pb.Heartbeat{pbs[end]}})
		if end > 0 && used+sz > maxUploadBatchBytes {
			break
		}
		used += sz
		end++
	}
	req.Heartbeats = pbs[:end]
	if err := stream.Send(req); err != nil {
		c.abortUploadOnErr(ctx, cancelSession, "sending heartbeats failed", err)
		return false
	}
	if end > 0 {
		*sentUpTo = hbs[end-1].Seq //nolint:gosec // G602: end is at most len(hbs)
	}
	return true
}

func toStoreMonitor(pm *pb.ProbeMonitor, rev uint64) store.Monitor {
	cfg := json.RawMessage(bytes.Clone(pm.GetConfigJson()))
	if len(cfg) == 0 {
		cfg = json.RawMessage("{}")
	}
	return store.Monitor{
		TenantID:        pm.GetTenantId(),
		ID:              pm.GetId(),
		Type:            pm.GetType(),
		Config:          cfg,
		IntervalSeconds: int(pm.GetIntervalSeconds()),
		TimeoutSeconds:  int(pm.GetTimeoutSeconds()),
		Revision:        rev,
	}
}

func probeMonitorEqual(a, b *pb.ProbeMonitor) bool {
	return a.GetId() == b.GetId() &&
		a.GetTenantId() == b.GetTenantId() &&
		a.GetType() == b.GetType() &&
		a.GetIntervalSeconds() == b.GetIntervalSeconds() &&
		a.GetTimeoutSeconds() == b.GetTimeoutSeconds() &&
		a.GetSsrfProtection() == b.GetSsrfProtection() &&
		bytes.Equal(a.GetConfigJson(), b.GetConfigJson())
}

func heartbeatsToPB(hbs []store.Heartbeat) []*pb.Heartbeat {
	out := make([]*pb.Heartbeat, len(hbs))
	for i, h := range hbs {
		details := checker.SanitizeDetailsJSON(h.Details)
		out[i] = &pb.Heartbeat{
			NodeId:      h.NodeID,
			Incarnation: h.Incarnation,
			Seq:         h.Seq,
			TenantId:    h.TenantID,
			MonitorId:   h.MonitorID,
			TsMs:        h.TsMs,
			Status:      pb.CheckStatus(h.Status), //nolint:gosec // G115: status values 1..3
			LatencyMs:   uint32(min(max(h.LatencyMs, 0), math.MaxUint32)),
			ErrorClass:  cluster.ErrorClassToProto(h.ErrorClass),
			Message:     checker.SanitizeMessage(h.Message),
			DetailsJson: details,
		}
	}
	return out
}

// isPeerRevoked reports whether the probe itself refused the voter because it
// was removed from the cluster. gRPC passes a handshake error on as text only.
func isPeerRevoked(err error) bool {
	return errors.Is(err, pki.ErrPeerRevoked) || strings.Contains(err.Error(), pki.ErrPeerRevoked.Error())
}

func isCertRejected(err error) bool {
	if err == nil || isPeerRevoked(err) {
		return false
	}
	if status.Code(err) == codes.PermissionDenied {
		return true
	}
	if errors.Is(err, pki.ErrRevoked) || errors.Is(err, pki.ErrWrongCluster) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "revoked") ||
		strings.Contains(msg, "bad certificate") ||
		strings.Contains(msg, "unknown certificate authority") ||
		strings.Contains(msg, "certificate signed by unknown authority")
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

func (c *Client) watchSessionTimeout(sessCtx context.Context, addr string, conn *grpc.ClientConn, watchdog *time.Timer, firstReceived *atomic.Bool, watchDone <-chan struct{}, sessCancel context.CancelFunc) {
	select {
	case <-watchDone:
	case <-sessCtx.Done():
	case <-watchdog.C:
		if firstReceived.Load() {
			c.log.Warn("probe session tick timeout, failing over", "voter", addr, "timeout", c.opts.SessionTimeout)
		} else {
			c.log.Warn("probe session initial snapshot timeout, failing over", "voter", addr, "timeout", c.opts.ConnectTimeout)
		}
		sessCancel()
		_ = conn.Close()
	}
}

func nilIfEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
