// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusternet

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

const (
	maxJoinRequestBytes      = 32 << 10
	maxSubscribeRequestBytes = 32 << 10
	maxUploadHeartbeats      = 500
	maxStreamHeartbeats      = 1000
	heartbeatsFieldNumber    = 1
)

// guardedProtoCodec wraps the standard protobuf CodecV2 to reject oversized
// anonymous/probe messages and excessive repeated heartbeat entries before
// proto.Unmarshal allocates structs (audit #22, #84).
type guardedProtoCodec struct {
	base encoding.CodecV2
}

func newGuardedProtoCodec() encoding.CodecV2 {
	return &guardedProtoCodec{base: encoding.GetCodecV2("proto")}
}

func (c *guardedProtoCodec) Name() string {
	return c.base.Name()
}

func (c *guardedProtoCodec) Marshal(v any) (mem.BufferSlice, error) {
	return c.base.Marshal(v)
}

func (c *guardedProtoCodec) Unmarshal(data mem.BufferSlice, v any) error {
	switch v.(type) {
	case *pb.JoinRequest:
		if data.Len() > maxJoinRequestBytes {
			return status.Error(codes.InvalidArgument, "join request exceeds maximum size")
		}
	case *pb.SubscribeRequest:
		if data.Len() > maxSubscribeRequestBytes {
			return status.Error(codes.InvalidArgument, "subscribe request exceeds maximum size")
		}
	case *pb.UploadHeartbeatsRequest:
		if countTopLevelField(data, heartbeatsFieldNumber, maxUploadHeartbeats) > maxUploadHeartbeats {
			return status.Error(codes.InvalidArgument, "upload batch exceeds 500 heartbeats")
		}
	case *pb.StreamHeartbeatsRequest:
		if countTopLevelField(data, heartbeatsFieldNumber, maxStreamHeartbeats) > maxStreamHeartbeats {
			return status.Error(codes.InvalidArgument, "replication batch exceeds 1000 heartbeats")
		}
	}
	return c.base.Unmarshal(data, v)
}

// countTopLevelField scans the raw protobuf wire bytes for fieldNum and stops
// once count exceeds limit (returning limit+1). Wire errors stop the scan so
// base.Unmarshal reports the standard decode error.
func countTopLevelField(data mem.BufferSlice, fieldNum protowire.Number, limit int) int {
	raw := data.Materialize()
	count := 0
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeTag(raw)
		if n < 0 {
			return count
		}
		raw = raw[n:]
		m := protowire.ConsumeFieldValue(num, typ, raw)
		if m < 0 {
			return count
		}
		raw = raw[m:]
		if num == fieldNum {
			count++
			if count > limit {
				return count
			}
		}
	}
	return count
}
