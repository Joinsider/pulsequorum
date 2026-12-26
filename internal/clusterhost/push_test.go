// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/push"
	"github.com/joinsider/pulsequorum/internal/store"
)

// TestPushThroughAnyVoterAndFailover covers ADR 0045 with three voters
// (FA-CHK-50 ff.): a push received by a follower reaches every voter, and a
// push received while the leader goes away is stored by its successor.
func TestPushThroughAnyVoterAndFailover(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	voters := startThreeVotersForProbes(ctx, t, 0)
	eventually(t, "command level reaches push level", 30*time.Second, func() bool {
		for _, v := range voters {
			lvl, err := v.host.Node.CommandLevel(ctx)
			if err != nil || lvl < cluster.PushCommandLevel {
				return false
			}
		}
		return true
	})

	leader := findLeader(voters)
	if leader == nil {
		t.Fatal("no leader")
	}
	id := uuid.NewString()
	cmd, err := cluster.NewPutMonitor("", cluster.DefaultTenantID, id, cluster.MonitorDocument{
		Name: "job", Type: cluster.PushMonitorType, Config: json.RawMessage(`{"periodSeconds":60}`),
		IntervalSeconds: 60, TimeoutSeconds: 10, RecoveryThreshold: 1,
		Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := leader.host.Node.Apply(ctx, cmd); err != nil || res.Err != nil {
		t.Fatalf("put monitor: %v, %v", err, res.Err)
	}
	// A monitor without a token has no push state to write to.
	_, hash, err := auth.NewPushToken()
	if err != nil {
		t.Fatal(err)
	}
	if res, err := leader.host.Node.Apply(ctx, cluster.NewSetPushToken("", cluster.DefaultTenantID, id, hash)); err != nil || res.Err != nil {
		t.Fatalf("set push token: %v, %v", err, res.Err)
	}

	collectors := map[*testNode]*push.Collector{}
	for _, v := range voters {
		c := push.New(push.Options{Cluster: v.host.Node, State: v.state,
			Logger: slog.New(slog.DiscardHandler), FlushInterval: 50 * time.Millisecond})
		collectors[v] = c
		go c.Run(ctx)
	}
	accept := func(v *testNode, atMs int64, message string) bool {
		return collectors[v].Accept(ctx, store.Push{TenantID: cluster.DefaultTenantID, MonitorID: id,
			ReceivedMs: atMs, Message: message})
	}
	waitPush := func(nodes []*testNode, atMs int64, message string) {
		t.Helper()
		eventually(t, "push "+message+" on every live voter", 30*time.Second, func() bool {
			for _, v := range nodes {
				st, err := collectors[v].PushState(ctx, cluster.DefaultTenantID, id)
				if err != nil || st.Last.UnixMilli() != atMs || st.Message != message {
					return false
				}
			}
			return true
		})
	}

	var survivors []*testNode
	for _, v := range voters {
		if v != leader {
			survivors = append(survivors, v)
		}
	}
	now := time.Now().UnixMilli()
	if !accept(survivors[0], now, "via-follower") {
		t.Fatal("the push received by a follower was not stored")
	}
	waitPush(voters, now, "via-follower")

	// The push races with the election on purpose: whether it is answered as
	// stored or only as queued, it must not get lost.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop(t, leader)
	}()
	accept(survivors[1], now+1, "during-failover")
	<-stopped
	waitPush(survivors, now+1, "during-failover")
	if findLeader(survivors) == nil {
		t.Fatal("no leader among the survivors")
	}

	// An older push that arrives late does not replace the newer one.
	if !accept(survivors[0], now, "late") {
		t.Fatal("the late push was not processed")
	}
	waitPush(survivors, now+1, "during-failover")
}
