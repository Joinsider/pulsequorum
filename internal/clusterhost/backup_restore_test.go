// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/joinsider/pulsequorum/internal/admincli"
	"github.com/joinsider/pulsequorum/internal/alert"
	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Business data and rollup of the source cluster. The IDs are fixed so the
// restored cluster can be checked for the same records.
const (
	restoreTenantID   = "t-restore"
	restoreUserID     = "0190a6c2-7d1e-7b00-8000-0000000000e1"
	restoreMonitorID  = "m-restore"
	restoreChannelID  = "ch-restore"
	restoreChannelURL = "https://hooks.example.test/restore-secret-token"
	restoreBucketMs   = 60_000
	restoreStartMs    = 1_767_225_600_000
)

// backupIDPattern extracts the backup ID from the summary of admin backup.
var backupIDPattern = regexp.MustCompile(`(?m)^backup (\S+) written to`)

// restoreVars returns the environment of an admin command on n. The advertise
// address is set explicitly: the CLI defaults it to NODE_NAME:port.
func restoreVars(n *testNode) map[string]string {
	return map[string]string{"DATA_DIR": n.dir, "NODE_NAME": "n", "CLUSTER_ADVERTISE": n.addr}
}

// applyCommand proposes cmd on n and fails on an error or a rejected command.
func applyCommand(ctx context.Context, t *testing.T, n *testNode, cmd *pb.Command) {
	t.Helper()
	res, err := n.host.Node.Apply(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if res.Err != nil {
		t.Fatal(res.Err)
	}
}

// seedRestoreData writes a tenant, an operator, a notification channel whose
// URL is a secret, a monitor on that channel and one rollup to the source.
func seedRestoreData(ctx context.Context, t *testing.T, src *testNode) {
	t.Helper()
	tenant, err := cluster.NewPutTenant("", restoreTenantID, cluster.TenantDocument{Name: "Restore", Plan: "default"})
	if err != nil {
		t.Fatal(err)
	}
	applyCommand(ctx, t, src, tenant)

	hash, err := auth.HashPassword("restore-operator-pass")
	if err != nil {
		t.Fatal(err)
	}
	user, err := cluster.NewPutUser("", cluster.DefaultTenantID, restoreUserID, cluster.UserDocument{
		Username: "operator", DisplayName: "Operator", PasswordHash: hash, Role: "platform-admin",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	applyCommand(ctx, t, src, user)

	enc, err := alert.EncryptURL(src.keyring, restoreChannelID, restoreChannelURL)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := cluster.NewPutChannel("", cluster.DefaultTenantID, restoreChannelID, cluster.ChannelDocument{
		Name: restoreChannelID, Kind: store.ChannelWebhook, URLEnc: enc, Events: []string{store.EventDown, store.EventUp},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	applyCommand(ctx, t, src, channel)

	doc := cluster.MonitorDocument{Name: "web", Type: "http", IntervalSeconds: 60, TimeoutSeconds: 10,
		RecoveryThreshold: 1, Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority",
		NotificationChannelIDs: []string{restoreChannelID}}
	monitor, err := cluster.NewPutMonitor("", cluster.DefaultTenantID, restoreMonitorID, doc, 0)
	if err != nil {
		t.Fatal(err)
	}
	applyCommand(ctx, t, src, monitor)

	// Rollups are compacted by a job in production; the metrics store takes
	// them directly here. The heartbeats of produce are not exported.
	rollup := store.Rollup{TenantID: cluster.DefaultTenantID, MonitorID: restoreMonitorID, NodeID: src.id,
		BucketMs: restoreBucketMs, StartMs: restoreStartMs, UpMs: restoreBucketMs, LatencyCount: 3, LatencyAvg: 12.5, LatencyP95: 20}
	if err := src.metrics.PutRollups(ctx, []store.Rollup{rollup}, nil); err != nil {
		t.Fatal(err)
	}
}

// businessDataErr returns nil if n holds the business data of the source.
func businessDataErr(ctx context.Context, n *testNode) error {
	if _, err := n.state.GetTenant(ctx, restoreTenantID); err != nil {
		return err
	}
	if _, err := n.state.GetUser(ctx, cluster.DefaultTenantID, restoreUserID); err != nil {
		return err
	}
	if _, err := n.state.GetMonitor(ctx, cluster.DefaultTenantID, restoreMonitorID); err != nil {
		return err
	}
	_, err := n.state.GetChannel(ctx, cluster.DefaultTenantID, restoreChannelID)
	return err
}

// rollupsOf returns the rollups of the restore monitor of nodeID in n's metrics.db.
func rollupsOf(ctx context.Context, t *testing.T, n *testNode, nodeID string) []store.Rollup {
	t.Helper()
	rows, err := n.metrics.ListRollups(ctx, cluster.DefaultTenantID, store.RollupQuery{
		MonitorID: restoreMonitorID, NodeID: nodeID, BucketMs: restoreBucketMs, FromMs: 0, ToMs: math.MaxInt64,
	})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// nodeStatus returns the GetStatus answer of n, asked over the cluster port.
func nodeStatus(ctx context.Context, t *testing.T, n *testNode) *pb.GetStatusResponse {
	t.Helper()
	conn, err := clusternet.DialVoter(n.addr, n.host.sec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := pb.NewClusterServiceClient(conn).GetStatus(callCtx, &pb.GetStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// fingerprintOf returns the FSM fingerprint of n.
func fingerprintOf(ctx context.Context, t *testing.T, n *testNode) string {
	t.Helper()
	fp, err := n.state.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

// requireSameFingerprints waits until all nodes report the same FSM fingerprint
// and reports every node's fingerprint and applied index if they never do.
func requireSameFingerprints(ctx context.Context, t *testing.T, nodes []*testNode, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		fps := make([]string, len(nodes))
		same := true
		for i, n := range nodes {
			fps[i] = fingerprintOf(ctx, t, n)
			same = same && fps[i] == fps[0]
		}
		if same {
			return
		}
		if time.Now().After(deadline) {
			var b strings.Builder
			for i, n := range nodes {
				fmt.Fprintf(&b, "\n  %s leader=%v applied=%d fingerprint=%s", n.id, n.host.Node.IsLeader(), n.host.Node.FSM().AppliedIndex(), fps[i])
			}
			t.Fatalf("FSM fingerprints differ after %s:%s", timeout, b.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitMemberAddress waits until leader's raft configuration lists moved as a
// voter at its current address.
func waitMemberAddress(t *testing.T, leader, moved *testNode, timeout time.Duration) {
	t.Helper()
	eventually(t, "new address of "+moved.id, timeout, func() bool {
		members, _, err := leader.host.Node.Members()
		if err != nil {
			return false
		}
		for _, m := range members {
			if m.ID == moved.id {
				return m.Address == moved.addr && m.Voter
			}
		}
		return false
	})
}

// leaderAmong waits until one of nodes leads and returns it.
func leaderAmong(t *testing.T, nodes []*testNode, timeout time.Duration) *testNode {
	t.Helper()
	var leader *testNode
	eventually(t, "a leader among the voters", timeout, func() bool {
		for _, n := range nodes {
			if n.host.Node.IsLeader() {
				leader = n
				return true
			}
		}
		return false
	})
	return leader
}

// followerOf returns a node of nodes that does not lead.
func followerOf(t *testing.T, nodes []*testNode) *testNode {
	t.Helper()
	for _, n := range nodes {
		if !n.host.Node.IsLeader() {
			return n
		}
	}
	t.Fatal("no follower among the voters")
	return nil
}

// replaceNode returns nodes with old replaced by repl.
func replaceNode(nodes []*testNode, old, repl *testNode) []*testNode {
	out := make([]*testNode, 0, len(nodes))
	for _, n := range nodes {
		if n == old {
			out = append(out, repl)
		} else {
			out = append(out, n)
		}
	}
	return out
}

// nodeByID returns the node of nodes with the given ID, or nil.
func nodeByID(nodes []*testNode, id string) *testNode {
	for _, n := range nodes {
		if n.id == id {
			return n
		}
	}
	return nil
}

// waitCommandLevel waits until n runs at least level. The leader raises the
// command level about two seconds after a start; the audit records of backups
// need BackupCommandLevel (ADR 0038), and below it they are only logged.
func waitCommandLevel(ctx context.Context, t *testing.T, n *testNode, level uint32) {
	t.Helper()
	eventually(t, "command level on "+n.id, 15*time.Second, func() bool {
		got, err := n.host.Node.CommandLevel(ctx)
		return err == nil && got >= level
	})
}

// requireRestoredLeader checks the restored state and the local side effects on
// the leader of the restored cluster: marker, business data, the secret URL
// under its own master key, the audit entry and the metrics import.
func requireRestoredLeader(ctx context.Context, t *testing.T, leader, src *testNode, backupID string) {
	t.Helper()
	marker, withMetrics, err := leader.state.RestoreMarker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if marker != backupID || !withMetrics {
		t.Fatalf("restore marker = %q (metrics %v), want %q with metrics", marker, withMetrics, backupID)
	}
	if err := businessDataErr(ctx, leader); err != nil {
		t.Fatalf("business data missing on the restored leader: %v", err)
	}

	ch, err := leader.state.GetChannel(ctx, cluster.DefaultTenantID, restoreChannelID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ch.URLEnc, restoreChannelURL) {
		t.Fatal("the channel URL is stored in clear")
	}
	target, err := alert.DecryptTarget(ctx, leader.keyring, ch)
	if err != nil {
		t.Fatalf("decrypt the restored channel URL with the target master key: %v", err)
	}
	if target.URL != restoreChannelURL {
		t.Fatal("the restored channel URL differs from the source")
	}

	page, err := leader.state.ListAudit(ctx, store.AuditQuery{Action: "backup.restore"})
	if err != nil {
		t.Fatal(err)
	}
	audited := false
	for _, e := range page.Entries {
		audited = audited || e.ObjectID == backupID
	}
	if !audited {
		t.Fatalf("no backup.restore audit entry for %s", backupID)
	}

	imported, err := leader.metrics.RestoredMetricsFrom(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if imported != backupID {
		t.Fatalf("metrics import marker = %q, want %q", imported, backupID)
	}
	if rows := rollupsOf(ctx, t, leader, src.id); len(rows) != 1 || rows[0].LatencyCount != 3 {
		t.Fatalf("restored rollups on the leader = %+v, want one with 3 latency samples", rows)
	}
}

// FA-OBS-03, ADR 0038 (points 3 to 5): a backup of a running cluster with
// metrics restores into a fresh single voter. Two new voters receive the
// restored state only through the Raft snapshot. Their metrics are imported
// per node, and a restart of a follower and of the leader keeps all of it.
// A second restore into the now larger cluster is refused.
func TestRestoreIntoFreshMultiNodeCluster(t *testing.T) {
	if testing.Short() {
		t.Skip("starts four voters and restores a backup")
	}
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// 1. Source cluster with business data.
	src, err := startNode(ctx, t, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "source leader", 10*time.Second, src.host.Node.IsLeader)
	writeNodeIDFile(t, src.dir, src.id)
	waitCommandLevel(ctx, t, src, cluster.BackupCommandLevel)
	seedRestoreData(ctx, t, src)

	// 2. Backup, sealed to an age key generated for this test.
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	idFile := filepath.Join(t.TempDir(), "identity.txt")
	if err := os.WriteFile(idFile, []byte(identity.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupFile := filepath.Join(t.TempDir(), "cluster.backup")
	code, _, errOut := runAdmin(t, restoreVars(src), "", "backup", "--out", backupFile,
		"--recipient", identity.Recipient().String(), "--metrics")
	if code != admincli.ExitOK {
		t.Fatalf("backup: exit %d, stderr %q", code, errOut)
	}
	if _, err := os.Stat(backupFile); err != nil {
		t.Fatalf("backup file: %v", err)
	}
	match := backupIDPattern.FindStringSubmatch(errOut)
	if match == nil {
		t.Fatalf("no backup ID in the summary %q", errOut)
	}
	backupID := match[1]

	// 3. Fresh target: a dry run changes nothing, the real restore succeeds.
	target, err := startNode(ctx, t, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "target leader", 10*time.Second, target.host.Node.IsLeader)
	writeNodeIDFile(t, target.dir, target.id)
	// From this level on the node replaces its first certificate once and
	// records it, which changes the state too.
	waitCommandLevel(ctx, t, target, cluster.CARotationCommandLevel)
	eventually(t, "recorded certificate of the target", 10*time.Second, func() bool {
		_, err := target.state.GetIssuedCert(ctx, pki.SerialString(target.host.Cert.Leaf()))
		return err == nil
	})
	before := fingerprintOf(ctx, t, target)

	code, out, errOut := runAdmin(t, restoreVars(target), "", "restore", "--in", backupFile, "--identity-file", idFile)
	if code != admincli.ExitOK || !strings.Contains(out, "dry run only") {
		t.Fatalf("dry run: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if marker, _, _ := target.state.RestoreMarker(ctx); marker != "" {
		t.Fatalf("dry run set the restore marker to %q", marker)
	}
	if fingerprintOf(ctx, t, target) != before {
		t.Fatal("the dry run changed the state of the target")
	}

	code, out, errOut = runAdmin(t, restoreVars(target), "", "restore", "--in", backupFile, "--identity-file", idFile, "--yes")
	if code != admincli.ExitOK || !strings.Contains(out, fmt.Sprintf("restored backup %q", backupID)) {
		t.Fatalf("restore: exit %d, stdout %q, stderr %q", code, out, errOut)
	}

	// 4. The restored leader holds everything the backup carried.
	requireRestoredLeader(ctx, t, target, src, backupID)

	// 5. Two new voters. The restored state is not in any log entry, so the
	// data reaching them proves that they received the snapshot.
	j1, err := startNode(ctx, t, []string{target.addr}, joinToken(ctx, t, target))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "j1 voter", 30*time.Second, func() bool { return isVoter(target, j1.id) })
	j2, err := startNode(ctx, t, []string{target.addr}, joinToken(ctx, t, target))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "j2 voter", 30*time.Second, func() bool { return isVoter(target, j2.id) })
	nodes := []*testNode{target, j1, j2}
	eventually(t, "three voters", 10*time.Second, func() bool { return memberCount(target) == 3 })
	for _, n := range []*testNode{j1, j2} {
		eventually(t, "business data on "+n.id, 30*time.Second, func() bool { return businessDataErr(ctx, n) == nil })
	}
	requireSameFingerprints(ctx, t, nodes, 30*time.Second)

	// 6. Metrics import: pending on both joiners, done on the leader.
	if nodeStatus(ctx, t, target).GetMetricsImportPending() {
		t.Error("the restored leader reports a pending metrics import")
	}
	for _, n := range []*testNode{j1, j2} {
		eventually(t, "metrics import pending on "+n.id, 15*time.Second, func() bool {
			return nodeStatus(ctx, t, n).GetMetricsImportPending()
		})
	}
	code, out, errOut = runAdmin(t, restoreVars(j1), "", "restore-metrics", "--in", backupFile, "--identity-file", idFile)
	if code != admincli.ExitOK || !strings.Contains(out, fmt.Sprintf("imported the metrics of backup %q", backupID)) {
		t.Fatalf("restore-metrics: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if nodeStatus(ctx, t, j1).GetMetricsImportPending() {
		t.Error("j1 still reports a pending metrics import after restore-metrics")
	}
	if rows := rollupsOf(ctx, t, j1, src.id); len(rows) != 1 {
		t.Errorf("imported rollups on j1 = %d, want 1", len(rows))
	}
	code, out, errOut = runAdmin(t, restoreVars(j1), "", "restore-metrics", "--in", backupFile, "--identity-file", idFile)
	if code != admincli.ExitOK || !strings.Contains(out, "already imported") {
		t.Fatalf("second restore-metrics: exit %d, stdout %q, stderr %q", code, out, errOut)
	}

	// 7. Restart a follower, then the leader. Everything must survive.
	// restart moves a node to a new address (FA-CLU-10). The next restart waits
	// until the cluster knows that address; two moves in a row could
	// otherwise leave both nodes with each other's old addresses.
	follower := followerOf(t, nodes)
	moved := restart(ctx, t, follower)
	nodes = replaceNode(nodes, follower, moved)
	leader := leaderAmong(t, nodes, 30*time.Second)
	waitMemberAddress(t, leader, moved, 30*time.Second)
	moved = restart(ctx, t, leader)
	nodes = replaceNode(nodes, leader, moved)
	leader = leaderAmong(t, nodes, 30*time.Second)
	waitMemberAddress(t, leader, moved, 30*time.Second)
	requireSameFingerprints(ctx, t, nodes, 30*time.Second)
	for _, n := range nodes {
		if err := businessDataErr(ctx, n); err != nil {
			t.Errorf("business data on %s after the restarts: %v", n.id, err)
		}
		if marker, withMetrics, err := n.state.RestoreMarker(ctx); err != nil || marker != backupID || !withMetrics {
			t.Errorf("restore marker on %s after the restarts = %q, %v, %v", n.id, marker, withMetrics, err)
		}
	}
	if nodeStatus(ctx, t, nodeByID(nodes, j1.id)).GetMetricsImportPending() {
		t.Error("j1 reports a pending metrics import after the restarts")
	}
	if !nodeStatus(ctx, t, nodeByID(nodes, j2.id)).GetMetricsImportPending() {
		t.Error("j2 lost its pending metrics import after the restarts; it has not imported yet")
	}
	if nodeStatus(ctx, t, nodeByID(nodes, target.id)).GetMetricsImportPending() {
		t.Error("the restored leader reports a pending metrics import after the restarts")
	}

	// 8. The cluster is no longer fresh: a second restore is refused.
	writeNodeIDFile(t, leader.dir, leader.id)
	code, out, errOut = runAdmin(t, restoreVars(leader), "", "restore", "--in", backupFile, "--identity-file", idFile, "--yes")
	if code == admincli.ExitOK {
		t.Fatalf("second restore succeeded; stdout %q", out)
	}
	if !strings.Contains(errOut, "not fresh") {
		t.Errorf("second restore: stderr %q, want the not-fresh refusal", errOut)
	}
	if err := businessDataErr(ctx, leader); err != nil {
		t.Errorf("business data changed by the refused restore: %v", err)
	}
}
