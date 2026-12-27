// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"

	"github.com/joinsider/pulsequorum/internal/store"
)

// failTx wraps a store transaction and fails the one method named in fail with
// errInjected. Every other method goes to the wrapped transaction. It covers
// the store failures of the apply helpers, which a healthy store does not produce.
type failTx struct {
	store.StateTx
	// fail names the method that fails; hits, if set, counts its calls.
	fail string
	hits *int
}

func (f failTx) ListNodes(ctx context.Context) ([]store.Node, error) {
	if f.fail == "ListNodes" {
		if f.hits != nil {
			*f.hits++
		}
		return nil, errInjected
	}
	return f.StateTx.ListNodes(ctx)
}

func (f failTx) PutTenant(ctx context.Context, t store.Tenant) error {
	if f.fail == "PutTenant" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutTenant(ctx, t)
}

func (f failTx) GetTenant(ctx context.Context, id string) (store.Tenant, error) {
	if f.fail == "GetTenant" {
		if f.hits != nil {
			*f.hits++
		}
		return store.Tenant{}, errInjected
	}
	return f.StateTx.GetTenant(ctx, id)
}

func (f failTx) GetTenantByOrg(ctx context.Context, orgID string) (store.Tenant, error) {
	if f.fail == "GetTenantByOrg" {
		if f.hits != nil {
			*f.hits++
		}
		return store.Tenant{}, errInjected
	}
	return f.StateTx.GetTenantByOrg(ctx, orgID)
}

func (f failTx) CountTenants(ctx context.Context, source string) (int, error) {
	if f.fail == "CountTenants" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.CountTenants(ctx, source)
}

func (f failTx) CountTenantsWithPlan(ctx context.Context, planID string) (int, error) {
	if f.fail == "CountTenantsWithPlan" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.CountTenantsWithPlan(ctx, planID)
}

func (f failTx) TenantUsage(ctx context.Context, tenantID string) (store.TenantUsage, error) {
	if f.fail == "TenantUsage" {
		if f.hits != nil {
			*f.hits++
		}
		return store.TenantUsage{}, errInjected
	}
	return f.StateTx.TenantUsage(ctx, tenantID)
}

func (f failTx) IsTenantDeleted(ctx context.Context, id string) (bool, error) {
	if f.fail == "IsTenantDeleted" {
		if f.hits != nil {
			*f.hits++
		}
		return false, errInjected
	}
	return f.StateTx.IsTenantDeleted(ctx, id)
}

func (f failTx) DeleteTenant(ctx context.Context, id string, deletedMs int64) error {
	if f.fail == "DeleteTenant" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteTenant(ctx, id, deletedMs)
}

func (f failTx) GetPlan(ctx context.Context, id string) (store.Plan, error) {
	if f.fail == "GetPlan" {
		if f.hits != nil {
			*f.hits++
		}
		return store.Plan{}, errInjected
	}
	return f.StateTx.GetPlan(ctx, id)
}

func (f failTx) PutPlan(ctx context.Context, p store.Plan) error {
	if f.fail == "PutPlan" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutPlan(ctx, p)
}

func (f failTx) DeletePlan(ctx context.Context, id string) error {
	if f.fail == "DeletePlan" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeletePlan(ctx, id)
}

func (f failTx) PutMonitor(ctx context.Context, m store.Monitor, expectedRevision uint64) error {
	if f.fail == "PutMonitor" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutMonitor(ctx, m, expectedRevision)
}

func (f failTx) DeleteMonitor(ctx context.Context, tenantID string, id string) error {
	if f.fail == "DeleteMonitor" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteMonitor(ctx, tenantID, id)
}

func (f failTx) GetMonitor(ctx context.Context, tenantID string, id string) (store.Monitor, error) {
	if f.fail == "GetMonitor" {
		if f.hits != nil {
			*f.hits++
		}
		return store.Monitor{}, errInjected
	}
	return f.StateTx.GetMonitor(ctx, tenantID, id)
}

func (f failTx) PutChannel(ctx context.Context, c store.NotificationChannel, expectedRevision uint64) error {
	if f.fail == "PutChannel" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutChannel(ctx, c, expectedRevision)
}

func (f failTx) DeleteChannel(ctx context.Context, tenantID string, id string) error {
	if f.fail == "DeleteChannel" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteChannel(ctx, tenantID, id)
}

func (f failTx) GetChannel(ctx context.Context, tenantID string, id string) (store.NotificationChannel, error) {
	if f.fail == "GetChannel" {
		if f.hits != nil {
			*f.hits++
		}
		return store.NotificationChannel{}, errInjected
	}
	return f.StateTx.GetChannel(ctx, tenantID, id)
}

func (f failTx) SetChannelState(ctx context.Context, tenantID string, id string, state string, lastError string) error {
	if f.fail == "SetChannelState" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetChannelState(ctx, tenantID, id, state, lastError)
}

func (f failTx) EnqueueAlert(ctx context.Context, a store.AlertDelivery) error {
	if f.fail == "EnqueueAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.EnqueueAlert(ctx, a)
}

func (f failTx) GetAlert(ctx context.Context, alertKey string, channelID string) (store.AlertDelivery, error) {
	if f.fail == "GetAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return store.AlertDelivery{}, errInjected
	}
	return f.StateTx.GetAlert(ctx, alertKey, channelID)
}

func (f failTx) UpdateAlert(ctx context.Context, a store.AlertDelivery) error {
	if f.fail == "UpdateAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.UpdateAlert(ctx, a)
}

func (f failTx) PruneAlerts(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneAlerts" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneAlerts(ctx, beforeMs)
}

func (f failTx) PutMaintenanceWindow(ctx context.Context, w store.MaintenanceWindow, expectedRevision uint64) error {
	if f.fail == "PutMaintenanceWindow" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutMaintenanceWindow(ctx, w, expectedRevision)
}

func (f failTx) DeleteMaintenanceWindow(ctx context.Context, tenantID string, id string) error {
	if f.fail == "DeleteMaintenanceWindow" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteMaintenanceWindow(ctx, tenantID, id)
}

func (f failTx) GetStatusPage(ctx context.Context, tenantID string, id string) (store.StatusPage, error) {
	if f.fail == "GetStatusPage" {
		if f.hits != nil {
			*f.hits++
		}
		return store.StatusPage{}, errInjected
	}
	return f.StateTx.GetStatusPage(ctx, tenantID, id)
}

func (f failTx) GetStatusPageBySlug(ctx context.Context, slug string) (store.StatusPage, error) {
	if f.fail == "GetStatusPageBySlug" {
		if f.hits != nil {
			*f.hits++
		}
		return store.StatusPage{}, errInjected
	}
	return f.StateTx.GetStatusPageBySlug(ctx, slug)
}

func (f failTx) PutStatusPage(ctx context.Context, p store.StatusPage, expectedRevision uint64) error {
	if f.fail == "PutStatusPage" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutStatusPage(ctx, p, expectedRevision)
}

func (f failTx) SetStatusPagePublished(ctx context.Context, tenantID string, id string, published bool, updatedMs int64, expectedRevision uint64) error {
	if f.fail == "SetStatusPagePublished" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetStatusPagePublished(ctx, tenantID, id, published, updatedMs, expectedRevision)
}

func (f failTx) DeleteStatusPage(ctx context.Context, tenantID string, id string) error {
	if f.fail == "DeleteStatusPage" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteStatusPage(ctx, tenantID, id)
}

func (f failTx) GetMonitorState(ctx context.Context, tenantID string, monitorID string) (store.MonitorState, error) {
	if f.fail == "GetMonitorState" {
		if f.hits != nil {
			*f.hits++
		}
		return store.MonitorState{}, errInjected
	}
	return f.StateTx.GetMonitorState(ctx, tenantID, monitorID)
}

func (f failTx) PutMonitorState(ctx context.Context, tenantID string, monitorID string, st store.MonitorState) error {
	if f.fail == "PutMonitorState" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutMonitorState(ctx, tenantID, monitorID, st)
}

func (f failTx) SetMonitorFlapping(ctx context.Context, tenantID string, monitorID string, flapping bool, sinceMs int64) error {
	if f.fail == "SetMonitorFlapping" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetMonitorFlapping(ctx, tenantID, monitorID, flapping, sinceMs)
}

func (f failTx) StatusChangesSince(ctx context.Context, tenantID string, monitorID string, fromMs int64) ([]store.StatusChange, error) {
	if f.fail == "StatusChangesSince" {
		if f.hits != nil {
			*f.hits++
		}
		return nil, errInjected
	}
	return f.StateTx.StatusChangesSince(ctx, tenantID, monitorID, fromMs)
}

func (f failTx) ListChannels(ctx context.Context, tenantID string) ([]store.NotificationChannel, error) {
	if f.fail == "ListChannels" {
		if f.hits != nil {
			*f.hits++
		}
		return nil, errInjected
	}
	return f.StateTx.ListChannels(ctx, tenantID)
}

func (f failTx) PruneStatusHistory(ctx context.Context, tenantID string, monitorID string, beforeMs int64) error {
	if f.fail == "PruneStatusHistory" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneStatusHistory(ctx, tenantID, monitorID, beforeMs)
}

func (f failTx) OpenIncident(ctx context.Context, inc store.Incident) error {
	if f.fail == "OpenIncident" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.OpenIncident(ctx, inc)
}

func (f failTx) ResolveIncident(ctx context.Context, tenantID string, monitorID string, resolvedMs int64) error {
	if f.fail == "ResolveIncident" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.ResolveIncident(ctx, tenantID, monitorID, resolvedMs)
}

func (f failTx) ReplaceStatusHistory(ctx context.Context, tenantID string, monitorID string, fromMs int64, toMs int64, entries []store.StatusChange) error {
	if f.fail == "ReplaceStatusHistory" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.ReplaceStatusHistory(ctx, tenantID, monitorID, fromMs, toMs, entries)
}

func (f failTx) InsertUnconfirmedAlerts(ctx context.Context, alerts []store.UnconfirmedAlert) error {
	if f.fail == "InsertUnconfirmedAlerts" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.InsertUnconfirmedAlerts(ctx, alerts)
}

func (f failTx) GetUnconfirmedAlert(ctx context.Context, nodeID string, localID int64) (store.UnconfirmedAlert, error) {
	if f.fail == "GetUnconfirmedAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return store.UnconfirmedAlert{}, errInjected
	}
	return f.StateTx.GetUnconfirmedAlert(ctx, nodeID, localID)
}

func (f failTx) ResolveUnconfirmedAlert(ctx context.Context, nodeID string, localID int64, verdict string, resolvedMs int64) error {
	if f.fail == "ResolveUnconfirmedAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.ResolveUnconfirmedAlert(ctx, nodeID, localID, verdict, resolvedMs)
}

func (f failTx) SetLastIssuedAt(ctx context.Context, ms int64) error {
	if f.fail == "SetLastIssuedAt" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetLastIssuedAt(ctx, ms)
}

func (f failTx) LastIssuedAt(ctx context.Context) (int64, error) {
	if f.fail == "LastIssuedAt" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.LastIssuedAt(ctx)
}

func (f failTx) PutSecretKey(ctx context.Context, k store.SecretKey) error {
	if f.fail == "PutSecretKey" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutSecretKey(ctx, k)
}

func (f failTx) ListClusterCAs(ctx context.Context) ([]store.ClusterCA, error) {
	if f.fail == "ListClusterCAs" {
		if f.hits != nil {
			*f.hits++
		}
		return nil, errInjected
	}
	return f.StateTx.ListClusterCAs(ctx)
}

func (f failTx) GetJoinToken(ctx context.Context, id string) (store.JoinToken, error) {
	if f.fail == "GetJoinToken" {
		if f.hits != nil {
			*f.hits++
		}
		return store.JoinToken{}, errInjected
	}
	return f.StateTx.GetJoinToken(ctx, id)
}

func (f failTx) PutClusterCA(ctx context.Context, ca store.ClusterCA) error {
	if f.fail == "PutClusterCA" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutClusterCA(ctx, ca)
}

func (f failTx) SetClusterCAState(ctx context.Context, fingerprint string, state store.CAState, activatedMs int64) error {
	if f.fail == "SetClusterCAState" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetClusterCAState(ctx, fingerprint, state, activatedMs)
}

func (f failTx) DeleteClusterCA(ctx context.Context, fingerprint string) error {
	if f.fail == "DeleteClusterCA" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteClusterCA(ctx, fingerprint)
}

func (f failTx) PutIssuedCert(ctx context.Context, c store.IssuedCert) error {
	if f.fail == "PutIssuedCert" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutIssuedCert(ctx, c)
}

func (f failTx) PruneIssuedCerts(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneIssuedCerts" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneIssuedCerts(ctx, beforeMs)
}

func (f failTx) SetPushToken(ctx context.Context, tenantID string, monitorID string, tokenHash string, tokenMs int64) error {
	if f.fail == "SetPushToken" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetPushToken(ctx, tenantID, monitorID, tokenHash, tokenMs)
}

func (f failTx) RecordPush(ctx context.Context, p store.Push) (bool, error) {
	if f.fail == "RecordPush" {
		if f.hits != nil {
			*f.hits++
		}
		return false, errInjected
	}
	return f.StateTx.RecordPush(ctx, p)
}

func (f failTx) DeleteUnusedJoinTokens(ctx context.Context) error {
	if f.fail == "DeleteUnusedJoinTokens" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteUnusedJoinTokens(ctx)
}

func (f failTx) InsertJoinToken(ctx context.Context, t store.JoinToken) error {
	if f.fail == "InsertJoinToken" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.InsertJoinToken(ctx, t)
}

func (f failTx) MarkJoinTokenUsed(ctx context.Context, id string, usedMs int64, usedBy string) error {
	if f.fail == "MarkJoinTokenUsed" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.MarkJoinTokenUsed(ctx, id, usedMs, usedBy)
}

func (f failTx) DeleteJoinToken(ctx context.Context, id string) error {
	if f.fail == "DeleteJoinToken" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteJoinToken(ctx, id)
}

func (f failTx) PruneJoinTokens(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneJoinTokens" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneJoinTokens(ctx, beforeMs)
}

func (f failTx) PutRevokedCert(ctx context.Context, c store.RevokedCert) error {
	if f.fail == "PutRevokedCert" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutRevokedCert(ctx, c)
}

func (f failTx) PruneRevokedCerts(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneRevokedCerts" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneRevokedCerts(ctx, beforeMs)
}

func (f failTx) PutRevokedNode(ctx context.Context, n store.RevokedNode) error {
	if f.fail == "PutRevokedNode" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutRevokedNode(ctx, n)
}

func (f failTx) GetRevokedNode(ctx context.Context, nodeID string) (store.RevokedNode, error) {
	if f.fail == "GetRevokedNode" {
		if f.hits != nil {
			*f.hits++
		}
		return store.RevokedNode{}, errInjected
	}
	return f.StateTx.GetRevokedNode(ctx, nodeID)
}

func (f failTx) GetNode(ctx context.Context, id string) (store.Node, error) {
	if f.fail == "GetNode" {
		if f.hits != nil {
			*f.hits++
		}
		return store.Node{}, errInjected
	}
	return f.StateTx.GetNode(ctx, id)
}

func (f failTx) PutNode(ctx context.Context, n store.Node) error {
	if f.fail == "PutNode" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutNode(ctx, n)
}

func (f failTx) DeleteNode(ctx context.Context, id string) error {
	if f.fail == "DeleteNode" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteNode(ctx, id)
}

func (f failTx) SetNodeConnectivity(ctx context.Context, nodeID string, impaired bool, reason string, atMs int64) error {
	if f.fail == "SetNodeConnectivity" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetNodeConnectivity(ctx, nodeID, impaired, reason, atMs)
}

func (f failTx) CountUsers(ctx context.Context) (int, error) {
	if f.fail == "CountUsers" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.CountUsers(ctx)
}

func (f failTx) GetUser(ctx context.Context, tenantID string, id string) (store.User, error) {
	if f.fail == "GetUser" {
		if f.hits != nil {
			*f.hits++
		}
		return store.User{}, errInjected
	}
	return f.StateTx.GetUser(ctx, tenantID, id)
}

func (f failTx) PutUser(ctx context.Context, u store.User, expectedRevision uint64) error {
	if f.fail == "PutUser" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutUser(ctx, u, expectedRevision)
}

func (f failTx) DeleteUser(ctx context.Context, tenantID string, id string) error {
	if f.fail == "DeleteUser" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteUser(ctx, tenantID, id)
}

func (f failTx) SetLastLogin(ctx context.Context, tenantID string, userID string, ms int64) error {
	if f.fail == "SetLastLogin" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetLastLogin(ctx, tenantID, userID, ms)
}

func (f failTx) CountEnabledUsersWithRole(ctx context.Context, tenantID string, role string, excludeUserID string) (int, error) {
	if f.fail == "CountEnabledUsersWithRole" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.CountEnabledUsersWithRole(ctx, tenantID, role, excludeUserID)
}

func (f failTx) PutSigningKey(ctx context.Context, k store.SigningKey) error {
	if f.fail == "PutSigningKey" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutSigningKey(ctx, k)
}

func (f failTx) GetSession(ctx context.Context, tokenHash string) (store.Session, error) {
	if f.fail == "GetSession" {
		if f.hits != nil {
			*f.hits++
		}
		return store.Session{}, errInjected
	}
	return f.StateTx.GetSession(ctx, tokenHash)
}

func (f failTx) InsertSession(ctx context.Context, s store.Session) error {
	if f.fail == "InsertSession" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.InsertSession(ctx, s)
}

func (f failTx) MarkSessionUsed(ctx context.Context, tokenHash string, ms int64) error {
	if f.fail == "MarkSessionUsed" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.MarkSessionUsed(ctx, tokenHash, ms)
}

func (f failTx) RevokeSessionFamily(ctx context.Context, familyID string, ms int64) error {
	if f.fail == "RevokeSessionFamily" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.RevokeSessionFamily(ctx, familyID, ms)
}

func (f failTx) RevokeUserSessions(ctx context.Context, tenantID string, userID string, ms int64) error {
	if f.fail == "RevokeUserSessions" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.RevokeUserSessions(ctx, tenantID, userID, ms)
}

func (f failTx) RevokeTenantSessions(ctx context.Context, tenantID string, ms int64) error {
	if f.fail == "RevokeTenantSessions" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.RevokeTenantSessions(ctx, tenantID, ms)
}

func (f failTx) PruneSessions(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneSessions" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneSessions(ctx, beforeMs)
}

func (f failTx) InsertAPIToken(ctx context.Context, t store.APIToken) error {
	if f.fail == "InsertAPIToken" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.InsertAPIToken(ctx, t)
}

func (f failTx) GetAPIToken(ctx context.Context, tenantID string, id string) (store.APIToken, error) {
	if f.fail == "GetAPIToken" {
		if f.hits != nil {
			*f.hits++
		}
		return store.APIToken{}, errInjected
	}
	return f.StateTx.GetAPIToken(ctx, tenantID, id)
}

func (f failTx) CountAPITokens(ctx context.Context, tenantID string) (int, error) {
	if f.fail == "CountAPITokens" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.CountAPITokens(ctx, tenantID)
}

func (f failTx) DeleteAPIToken(ctx context.Context, tenantID string, id string) error {
	if f.fail == "DeleteAPIToken" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteAPIToken(ctx, tenantID, id)
}

func (f failTx) PruneAPITokens(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneAPITokens" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneAPITokens(ctx, beforeMs)
}

func (f failTx) InsertAudit(ctx context.Context, entries []store.AuditEntry) error {
	if f.fail == "InsertAudit" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.InsertAudit(ctx, entries)
}

func (f failTx) PruneAudit(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneAudit" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneAudit(ctx, beforeMs)
}

func (f failTx) SetAppliedIndex(ctx context.Context, index uint64) error {
	if f.fail == "SetAppliedIndex" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetAppliedIndex(ctx, index)
}

func (f failTx) CommandLevel(ctx context.Context) (uint32, error) {
	if f.fail == "CommandLevel" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.CommandLevel(ctx)
}

func (f failTx) SetCommandLevel(ctx context.Context, level uint32) error {
	if f.fail == "SetCommandLevel" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.SetCommandLevel(ctx, level)
}

func (f failTx) GetDedup(ctx context.Context, requestID string) (store.DedupEntry, error) {
	if f.fail == "GetDedup" {
		if f.hits != nil {
			*f.hits++
		}
		return store.DedupEntry{}, errInjected
	}
	return f.StateTx.GetDedup(ctx, requestID)
}

func (f failTx) PutDedup(ctx context.Context, e store.DedupEntry) error {
	if f.fail == "PutDedup" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutDedup(ctx, e)
}

func (f failTx) PruneDedup(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneDedup" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PruneDedup(ctx, beforeMs)
}

func (f failTx) GetSystemAlert(ctx context.Context, kind string, subject string) (store.SystemAlert, error) {
	if f.fail == "GetSystemAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return store.SystemAlert{}, errInjected
	}
	return f.StateTx.GetSystemAlert(ctx, kind, subject)
}

func (f failTx) PutSystemAlert(ctx context.Context, a store.SystemAlert) error {
	if f.fail == "PutSystemAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutSystemAlert(ctx, a)
}

func (f failTx) GetProbeAlert(ctx context.Context, tenantID string, probeID string) (store.ProbeAlert, error) {
	if f.fail == "GetProbeAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return store.ProbeAlert{}, errInjected
	}
	return f.StateTx.GetProbeAlert(ctx, tenantID, probeID)
}

func (f failTx) PutProbeAlert(ctx context.Context, a store.ProbeAlert) error {
	if f.fail == "PutProbeAlert" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutProbeAlert(ctx, a)
}

func (f failTx) DeleteProbeAlertsByProbe(ctx context.Context, probeID string) error {
	if f.fail == "DeleteProbeAlertsByProbe" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.DeleteProbeAlertsByProbe(ctx, probeID)
}

func (f failTx) CountTenantPrivateProbes(ctx context.Context, tenantID string) (int, error) {
	if f.fail == "CountTenantPrivateProbes" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.CountTenantPrivateProbes(ctx, tenantID)
}

func (f failTx) CountOpenTenantJoinTokens(ctx context.Context, tenantID string, nowMs int64) (int, error) {
	if f.fail == "CountOpenTenantJoinTokens" {
		if f.hits != nil {
			*f.hits++
		}
		return 0, errInjected
	}
	return f.StateTx.CountOpenTenantJoinTokens(ctx, tenantID, nowMs)
}

func (f failTx) PutNodeIncarnation(ctx context.Context, n store.NodeIncarnation) error {
	if f.fail == "PutNodeIncarnation" {
		if f.hits != nil {
			*f.hits++
		}
		return errInjected
	}
	return f.StateTx.PutNodeIncarnation(ctx, n)
}

func (f failTx) Fingerprint(ctx context.Context) (string, error) {
	if f.fail == "Fingerprint" {
		if f.hits != nil {
			*f.hits++
		}
		return "", errInjected
	}
	return f.StateTx.Fingerprint(ctx)
}

// stateTxMethods lists every method of store.StateTx.
var stateTxMethods = []string{
	"ListNodes",
	"PutTenant",
	"GetTenant",
	"GetTenantByOrg",
	"CountTenants",
	"CountTenantsWithPlan",
	"TenantUsage",
	"IsTenantDeleted",
	"DeleteTenant",
	"GetPlan",
	"PutPlan",
	"DeletePlan",
	"PutMonitor",
	"DeleteMonitor",
	"GetMonitor",
	"PutChannel",
	"DeleteChannel",
	"GetChannel",
	"SetChannelState",
	"EnqueueAlert",
	"GetAlert",
	"UpdateAlert",
	"PruneAlerts",
	"PutMaintenanceWindow",
	"DeleteMaintenanceWindow",
	"GetStatusPage",
	"GetStatusPageBySlug",
	"PutStatusPage",
	"SetStatusPagePublished",
	"DeleteStatusPage",
	"GetMonitorState",
	"PutMonitorState",
	"SetMonitorFlapping",
	"StatusChangesSince",
	"ListChannels",
	"PruneStatusHistory",
	"OpenIncident",
	"ResolveIncident",
	"ReplaceStatusHistory",
	"InsertUnconfirmedAlerts",
	"GetUnconfirmedAlert",
	"ResolveUnconfirmedAlert",
	"SetLastIssuedAt",
	"LastIssuedAt",
	"PutSecretKey",
	"ListClusterCAs",
	"GetJoinToken",
	"PutClusterCA",
	"SetClusterCAState",
	"DeleteClusterCA",
	"PutIssuedCert",
	"PruneIssuedCerts",
	"SetPushToken",
	"RecordPush",
	"DeleteUnusedJoinTokens",
	"InsertJoinToken",
	"MarkJoinTokenUsed",
	"DeleteJoinToken",
	"PruneJoinTokens",
	"PutRevokedCert",
	"PruneRevokedCerts",
	"PutRevokedNode",
	"GetRevokedNode",
	"GetNode",
	"PutNode",
	"DeleteNode",
	"SetNodeConnectivity",
	"CountUsers",
	"GetUser",
	"PutUser",
	"DeleteUser",
	"SetLastLogin",
	"CountEnabledUsersWithRole",
	"PutSigningKey",
	"GetSession",
	"InsertSession",
	"MarkSessionUsed",
	"RevokeSessionFamily",
	"RevokeUserSessions",
	"RevokeTenantSessions",
	"PruneSessions",
	"InsertAPIToken",
	"GetAPIToken",
	"CountAPITokens",
	"DeleteAPIToken",
	"PruneAPITokens",
	"InsertAudit",
	"PruneAudit",
	"SetAppliedIndex",
	"CommandLevel",
	"SetCommandLevel",
	"GetDedup",
	"PutDedup",
	"PruneDedup",
	"GetSystemAlert",
	"PutSystemAlert",
	"GetProbeAlert",
	"PutProbeAlert",
	"DeleteProbeAlertsByProbe",
	"CountTenantPrivateProbes",
	"CountOpenTenantJoinTokens",
	"PutNodeIncarnation",
	"Fingerprint",
}
