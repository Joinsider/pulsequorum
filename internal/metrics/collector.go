// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package metrics

import (
	"context"
	"crypto/x509"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/sysalert"
)

// raftStates are always exported, so a state change shows as a 0/1 flip.
var raftStates = []string{"Follower", "Candidate", "Leader", "Shutdown"}

// collector reads the Sources on every scrape. It is an unchecked collector:
// Describe sends nothing, so series can appear and disappear with the sources.
type collector struct {
	src Sources

	raftState, raftApplied, raftCommit, raftLastContact *prometheus.Desc
	replLag, replDropped, dbSize, dbWAL                 *prometheus.Desc
	diskFree, outboxPending, degraded                   *prometheus.Desc
	alertsActive, clockOffset, buildInfo                *prometheus.Desc
	caNotAfter, caRotationPhase                         *prometheus.Desc
}

func newCollector(src Sources) *collector {
	return &collector{
		src:             src,
		raftState:       prometheus.NewDesc("pulsequorum_raft_state", "Raft state of this node: 1 for the current state, 0 otherwise.", []string{"state"}, nil),
		raftApplied:     prometheus.NewDesc("pulsequorum_raft_applied_index", "Last applied Raft log index.", nil, nil),
		raftCommit:      prometheus.NewDesc("pulsequorum_raft_commit_index", "Last committed Raft log index.", nil, nil),
		raftLastContact: prometheus.NewDesc("pulsequorum_raft_last_contact_seconds", "Seconds since the last contact with the leader (0 on the leader).", nil, nil),
		replLag:         prometheus.NewDesc("pulsequorum_replication_lag_seconds", "Replication lag to a peer in seconds; -1 if the peer never caught up.", []string{"peer"}, nil),
		replDropped:     prometheus.NewDesc("pulsequorum_replication_dropped_total", "Replication messages dropped for a peer.", []string{"peer"}, nil),
		dbSize:          prometheus.NewDesc("pulsequorum_db_size_bytes", "Size of a database file in bytes.", []string{"db"}, nil),
		dbWAL:           prometheus.NewDesc("pulsequorum_db_wal_bytes", "Size of a database write-ahead log in bytes.", []string{"db"}, nil),
		diskFree:        prometheus.NewDesc("pulsequorum_disk_free_ratio", "Free share of the data directory's file system.", nil, nil),
		outboxPending:   prometheus.NewDesc("pulsequorum_outbox_pending", "Notifications in the outbox that are not delivered yet.", nil, nil),
		degraded:        prometheus.NewDesc("pulsequorum_degraded", "1 if the node is in degraded mode, 0 otherwise.", nil, nil),
		alertsActive:    prometheus.NewDesc("pulsequorum_system_alerts_active", "Active system alerts by kind.", []string{"kind"}, nil),
		clockOffset:     prometheus.NewDesc("pulsequorum_clock_offset_seconds", "Clock offset to a peer in seconds.", []string{"peer"}, nil),
		buildInfo:       prometheus.NewDesc("pulsequorum_build_info", "Build information; always 1.", []string{"version"}, nil),
		caNotAfter: prometheus.NewDesc("pulsequorum_ca_not_after_seconds",
			"Expiry of a cluster CA in Unix seconds, by state: active, next or previous. Only the states that exist are exported.",
			[]string{"state"}, nil),
		caRotationPhase: prometheus.NewDesc("pulsequorum_ca_rotation_phase",
			"Phase of the CA rotation: 0 none, 1 trust, 2 issue. The abort phase reports 2: two CAs are trusted and the formerly active one has yet to be removed.",
			nil, nil),
	}
}

// Describe implements prometheus.Collector. It sends nothing (unchecked collector).
func (*collector) Describe(chan<- *prometheus.Desc) {
	// Intentionally empty: unchecked collector whose series vary with Sources.
}

// Collect implements prometheus.Collector.
func (c *collector) Collect(ch chan<- prometheus.Metric) {
	c.collectRaft(ch)
	c.collectReplication(ch)
	c.collectStorage(ch)
	c.collectAlertsAndClock(ch)
	c.collectCAs(ch)
	version := c.src.Version
	if version == "" {
		version = "unknown"
	}
	c.gauge(ch, c.buildInfo, 1, version)
}

func (c *collector) collectRaft(ch chan<- prometheus.Metric) {
	s := c.src
	if s.RaftState != nil {
		current := s.RaftState()
		states := raftStates
		if !contains(states, current) {
			states = append(append([]string(nil), states...), current)
		}
		for _, st := range states {
			c.gauge(ch, c.raftState, boolValue(st == current), st)
		}
	}
	if s.RaftIndexes != nil {
		applied, commit, last := s.RaftIndexes()
		c.gauge(ch, c.raftApplied, float64(applied))
		c.gauge(ch, c.raftCommit, float64(commit))
		c.gauge(ch, c.raftLastContact, last.Seconds())
	}
}

func (c *collector) collectReplication(ch chan<- prometheus.Metric) {
	s := c.src
	if s.ReplicationLag != nil {
		for peer, lag := range s.ReplicationLag() {
			v := lag.Seconds()
			if lag < 0 {
				v = -1
			}
			c.gauge(ch, c.replLag, v, peer)
		}
	}
	if s.ReplicationDropped != nil {
		for peer, n := range s.ReplicationDropped() {
			ch <- prometheus.MustNewConstMetric(c.replDropped, prometheus.CounterValue, float64(n), peer)
		}
	}
}

func (c *collector) collectStorage(ch chan<- prometheus.Metric) {
	s := c.src
	if s.DBSizes != nil {
		for db, sz := range s.DBSizes() {
			c.gauge(ch, c.dbSize, float64(sz.Size), db)
			c.gauge(ch, c.dbWAL, float64(sz.WAL), db)
		}
	}
	if s.DiskFree != nil {
		if ratio, err := s.DiskFree(); err == nil {
			c.gauge(ch, c.diskFree, ratio)
		}
	}
	if s.OutboxPending != nil {
		ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
		n, err := s.OutboxPending(ctx)
		cancel()
		if err == nil {
			c.gauge(ch, c.outboxPending, float64(n))
		}
	}
}

func (c *collector) collectAlertsAndClock(ch chan<- prometheus.Metric) {
	s := c.src
	if s.Degraded != nil {
		c.gauge(ch, c.degraded, boolValue(s.Degraded()))
	}
	if s.SystemAlertsActive != nil {
		ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
		alerts, err := s.SystemAlertsActive(ctx)
		cancel()
		if err == nil {
			for kind, n := range alerts {
				c.gauge(ch, c.alertsActive, float64(n), kind)
			}
		}
	}
	if s.ClockOffsets != nil {
		for peer, off := range s.ClockOffsets() {
			c.gauge(ch, c.clockOffset, off.Seconds(), peer)
		}
	}
}

// collectCAs exports the expiry of every cluster CA by state and the phase of
// the CA rotation. Both come from the local replicated state (ADR 0039, 8); a
// CA that is removed stops being exported at the next scrape.
func (c *collector) collectCAs(ch chan<- prometheus.Metric) {
	if c.src.ClusterCAs == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
	defer cancel()
	cas, err := c.src.ClusterCAs(ctx)
	if err != nil {
		return
	}
	for _, ca := range cas {
		cert, err := x509.ParseCertificate(ca.CertDER)
		if err != nil {
			continue
		}
		c.gauge(ch, c.caNotAfter, float64(cert.NotAfter.Unix()), caStateLabel(ca.State))
	}
	c.gauge(ch, c.caRotationPhase, float64(sysalert.RotationPhase(cas)))
}

// caStateLabel is the state label of a CA; an empty state is the active one.
func caStateLabel(s store.CAState) string {
	if s == "" {
		return string(store.CAStateActive)
	}
	return string(s)
}

func (*collector) gauge(ch chan<- prometheus.Metric, d *prometheus.Desc, v float64, labels ...string) {
	ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
