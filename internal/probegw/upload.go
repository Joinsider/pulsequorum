// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

const (
	maxUploadBatch     = 500
	maxMessageBytes    = 1024
	maxDetailsBytes    = 16 << 10
	maxStreamsPerProbe = 8
	seqWalkPageSize    = 1000
	maxFutureSkew      = 5 * time.Minute
	pastWindowGrace    = time.Hour
)

// UploadHeartbeats receives buffered and live heartbeats from a probe,
// validates caller identity and tenant boundaries on every entry, persists
// valid heartbeats, and responds with the contiguous StreamPosition.
func (s *Server) UploadHeartbeats(stream pb.ProbeService_UploadHeartbeatsServer) error {
	ctx := stream.Context()
	caller, _, err := s.verifyProbe(ctx)
	if err != nil {
		return err
	}

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	token := s.sessions.registerUpload(caller.NodeID, s.now().UnixMilli(), cancel)
	defer s.sessions.unregisterUpload(caller.NodeID, token)

	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		hbs := req.GetHeartbeats()
		if len(hbs) > maxUploadBatch {
			return status.Errorf(codes.InvalidArgument, "batch of %d heartbeats exceeds %d", len(hbs), maxUploadBatch)
		}
		cost := max(len(hbs), 1)
		rate := max(defaultPerProbeMinRate, 2*s.sessions.expectedRate(caller.NodeID))
		if err := s.probeBucket(caller.NodeID, rate).wait(sctx, cost); err != nil {
			return err
		}
		if err := s.global.wait(sctx, cost); err != nil {
			return err
		}

		resp, err := s.processBatch(sctx, caller, req)
		if err != nil {
			return err
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
		s.sessions.touch(caller.NodeID, s.now().UnixMilli())
	}
}

type seqRef struct {
	inc string
	seq uint64
}

func (s *Server) processBatch(ctx context.Context, caller pki.Identity, req *pb.UploadHeartbeatsRequest) (*pb.UploadHeartbeatsResponse, error) {
	nowMs := s.now().UnixMilli()
	minTs := nowMs - (s.opts.BufferMaxAge + pastWindowGrace).Milliseconds()
	maxTs := nowMs + maxFutureSkew.Milliseconds()

	var (
		valid      = make([]store.Heartbeat, 0, len(req.GetHeartbeats()))
		discarded  []seqRef
		sessionInc = s.sessions.incarnation(caller.NodeID)
		batchInc   = sessionInc
		registry   []store.Node
	)
	if len(req.GetHeartbeats()) > 0 {
		var err error
		registry, err = s.opts.State.ListNodes(ctx)
		if err != nil {
			return nil, status.Errorf(codes.Unavailable, "list nodes: %v", err)
		}
	}

	for _, p := range req.GetHeartbeats() {
		if !validIncarnation(p.GetIncarnation()) {
			return nil, status.Error(codes.InvalidArgument, "heartbeat requires valid incarnation")
		}
		if sessionInc != "" && p.GetIncarnation() != sessionInc {
			return nil, status.Error(codes.InvalidArgument, "heartbeat incarnation does not match subscribed session")
		}
		if batchInc == "" {
			batchInc = p.GetIncarnation()
		} else if p.GetIncarnation() != batchInc {
			return nil, status.Error(codes.InvalidArgument, "heartbeat batch mixes incarnations")
		}
		hb, disc, err := s.validateUploadedHeartbeat(ctx, caller, p, registry, minTs, maxTs)
		if err != nil {
			return nil, err
		}
		if disc != nil {
			discarded = append(discarded, *disc)
			continue
		}
		valid = append(valid, hb)
	}

	if err := s.commitUploadedBatch(ctx, caller.NodeID, batchInc, req.GetLostBelow(), valid, discarded); err != nil {
		return nil, err
	}

	return &pb.UploadHeartbeatsResponse{
		Persisted: s.streamPositionFor(ctx, caller.NodeID, batchInc),
	}, nil
}

func (s *Server) validateUploadedHeartbeat(ctx context.Context, caller pki.Identity, p *pb.Heartbeat, registry []store.Node, minTs, maxTs int64) (store.Heartbeat, *seqRef, error) {
	if err := checkBatchIdentity(caller, p); err != nil {
		s.rejected("upload_identity")
		s.log.Warn("probe upload batch rejected: identity or tenant violation", "node_id", caller.NodeID, "cert_tenant", caller.TenantID, "hb_node", p.GetNodeId(), "hb_tenant", p.GetTenantId())
		return store.Heartbeat{}, nil, err
	}
	if !validIncarnation(p.GetIncarnation()) || p.GetMonitorId() == "" || p.GetSeq() == 0 {
		return store.Heartbeat{}, nil, status.Error(codes.InvalidArgument, "heartbeat requires valid incarnation, monitor_id and positive seq")
	}
	if p.GetTsMs() < minTs || p.GetTsMs() > maxTs {
		return store.Heartbeat{}, nil, status.Error(codes.InvalidArgument, "heartbeat timestamp outside allowed window")
	}
	details := bytes.Clone(p.GetDetailsJson())
	if len(details) == 0 {
		details = []byte("{}")
	}
	if len(p.GetMessage()) > maxMessageBytes || len(details) > maxDetailsBytes || !json.Valid(details) {
		return store.Heartbeat{}, nil, status.Error(codes.InvalidArgument, "heartbeat message or details invalid or too large")
	}

	m, err := s.opts.State.GetMonitor(ctx, p.GetTenantId(), p.GetMonitorId())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// ADR 0035 D4: deleted monitors are silently discarded while still
			// advancing the stream position so the buffer does not stall.
			return store.Heartbeat{}, &seqRef{inc: p.GetIncarnation(), seq: p.GetSeq()}, nil
		}
		return store.Heartbeat{}, nil, status.Errorf(codes.Unavailable, "check monitor: %v", err)
	}
	if (m.Paused || !s.opts.Assigner.Runs(m, registry, caller.NodeID)) && !s.sessions.wasRecentlyRemoved(caller.NodeID, m.ID, s.now()) {
		return store.Heartbeat{}, &seqRef{inc: p.GetIncarnation(), seq: p.GetSeq()}, nil
	}

	return store.Heartbeat{
		NodeID:      caller.NodeID,
		Incarnation: p.GetIncarnation(),
		Seq:         p.GetSeq(),
		TenantID:    p.GetTenantId(),
		MonitorID:   p.GetMonitorId(),
		TsMs:        p.GetTsMs(),
		Status:      store.CheckStatus(p.GetStatus()),
		LatencyMs:   int(p.GetLatencyMs()),
		ErrorClass:  cluster.ErrorClassFromProto(p.GetErrorClass()),
		Message:     p.GetMessage(),
		Details:     details,
	}, nil, nil
}

func (s *Server) ensureStreamQuota(ctx context.Context, nodeID, inc string) error {
	positions, err := s.opts.Metrics.NodeStreamPositions(ctx, nodeID)
	if err != nil {
		return status.Errorf(codes.Unavailable, "list node streams: %v", err)
	}
	for _, p := range positions {
		if p.Incarnation == inc {
			return nil
		}
	}
	if len(positions) < maxStreamsPerProbe {
		return nil
	}
	remaining := len(positions)
	for _, p := range positions {
		if remaining < maxStreamsPerProbe {
			break
		}
		has, err := s.opts.Metrics.StreamHasHeartbeats(ctx, nodeID, p.Incarnation)
		if err != nil {
			return status.Errorf(codes.Unavailable, "check stream heartbeats: %v", err)
		}
		if has {
			continue
		}
		if err := s.opts.Metrics.DeleteStreamPosition(ctx, nodeID, p.Incarnation); err != nil {
			return status.Errorf(codes.Unavailable, "reclaim empty stream position: %v", err)
		}
		remaining--
	}
	if remaining >= maxStreamsPerProbe {
		return status.Errorf(codes.ResourceExhausted, "probe %s reached max %d active streams", nodeID, maxStreamsPerProbe)
	}
	return nil
}

func (s *Server) commitUploadedBatch(ctx context.Context, nodeID, batchInc string, lost uint64, valid []store.Heartbeat, discarded []seqRef) error {
	if batchInc != "" && (lost > 1 || len(valid) > 0 || len(discarded) > 0) {
		if err := s.ensureStreamQuota(ctx, nodeID, batchInc); err != nil {
			return err
		}
	}
	if err := s.advanceLostPosition(ctx, nodeID, batchInc, lost); err != nil {
		return err
	}
	if err := s.storeAndPublishBatch(ctx, valid); err != nil {
		return err
	}
	if err := s.advanceDiscarded(ctx, nodeID, discarded); err != nil {
		return status.Errorf(codes.Unavailable, "advance discarded positions: %v", err)
	}
	return nil
}

func (s *Server) advanceLostPosition(ctx context.Context, nodeID, batchInc string, lost uint64) error {
	if lost <= 1 || batchInc == "" {
		return nil
	}
	if lost-1 <= s.streamPositionFor(ctx, nodeID, batchInc).GetSeq() {
		return nil
	}
	// Scoped strictly to caller.NodeID (ADR 0034 section 6, ADR 0035 D4).
	if err := s.opts.Metrics.AdvanceStreamPosition(ctx, store.StreamPosition{
		NodeID:      nodeID,
		Incarnation: batchInc,
		Seq:         lost - 1,
	}); err != nil {
		return status.Errorf(codes.Unavailable, "advance lost position: %v", err)
	}
	return nil
}

func (s *Server) storeAndPublishBatch(ctx context.Context, valid []store.Heartbeat) error {
	if len(valid) == 0 {
		return nil
	}
	inserted, err := s.opts.Metrics.InsertHeartbeats(ctx, valid)
	if err != nil {
		return status.Errorf(codes.Unavailable, "store heartbeats: %v", err)
	}
	if inserted == 0 {
		return nil
	}
	if s.opts.OnStored != nil {
		s.opts.OnStored(valid)
	}
	if s.opts.Publish != nil {
		s.opts.Publish(valid)
	}
	return nil
}

func checkBatchIdentity(caller pki.Identity, p *pb.Heartbeat) error {
	if p.GetNodeId() != caller.NodeID {
		return status.Error(codes.PermissionDenied, "heartbeat node_id does not match caller certificate")
	}
	if p.GetTenantId() == "" || p.GetTenantId() == store.SystemTenantID {
		return status.Error(codes.PermissionDenied, "invalid heartbeat tenant_id")
	}
	if caller.TenantID != "" && p.GetTenantId() != caller.TenantID {
		return status.Error(codes.PermissionDenied, "heartbeat tenant_id does not match caller certificate")
	}
	return nil
}

func (s *Server) advanceDiscarded(ctx context.Context, nodeID string, refs []seqRef) error {
	if len(refs) == 0 {
		return nil
	}
	byInc := make(map[string][]uint64)
	for _, ref := range refs {
		byInc[ref.inc] = append(byInc[ref.inc], ref.seq)
	}
	for inc, seqs := range byInc {
		if err := s.advanceDiscardedForIncarnation(ctx, nodeID, inc, seqs); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) advanceDiscardedForIncarnation(ctx context.Context, nodeID, inc string, seqs []uint64) error {
	slices.Sort(seqs)
	seqs = slices.Compact(seqs)
	cur := s.streamPositionFor(ctx, nodeID, inc).GetSeq()
	next, err := s.walkDiscardedSeqs(ctx, nodeID, inc, cur, seqs)
	if err != nil {
		return err
	}
	if next == cur {
		return nil
	}
	next, err = s.walkTrailingStoredSeqs(ctx, nodeID, inc, next)
	if err != nil {
		return err
	}
	return s.opts.Metrics.AdvanceStreamPosition(ctx, store.StreamPosition{
		NodeID:      nodeID,
		Incarnation: inc,
		Seq:         next,
	})
}

func (s *Server) walkDiscardedSeqs(ctx context.Context, nodeID, inc string, next uint64, seqs []uint64) (uint64, error) {
	for _, seq := range seqs {
		if seq <= next {
			continue
		}
		if seq == next+1 {
			next = seq
			continue
		}
		// There might be stored heartbeats between next and seq.
		for next < seq-1 {
			limit := int(min(seq-next-1, seqWalkPageSize))
			found, more, err := s.opts.Metrics.StreamSeqsAfter(ctx, nodeID, inc, next, seq-1, limit)
			if err != nil {
				return 0, err
			}
			var contiguous bool
			prev := next
			next, contiguous = advanceContiguousSeq(next, found)
			if !contiguous || !more || next == prev {
				break
			}
		}
		if seq != next+1 {
			break
		}
		next = seq
	}
	return next, nil
}

func (s *Server) walkTrailingStoredSeqs(ctx context.Context, nodeID, inc string, next uint64) (uint64, error) {
	// Advance past any contiguous stored heartbeats immediately following the
	// discarded sequence numbers (e.g. [1 stored, 2 deleted, 3 stored] -> 3).
	for {
		seqs, more, err := s.opts.Metrics.StreamSeqsAfter(ctx, nodeID, inc, next, 0, seqWalkPageSize)
		if err != nil {
			return 0, err
		}
		var fullBatch bool
		prev := next
		next, fullBatch = advanceContiguousSeq(next, seqs)
		if !more || !fullBatch || next == prev {
			return next, nil
		}
	}
}

func advanceContiguousSeq(next uint64, seqs []uint64) (uint64, bool) {
	for _, s := range seqs {
		if s != next+1 {
			return next, false
		}
		next = s
	}
	return next, true
}
