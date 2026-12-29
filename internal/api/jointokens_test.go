// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// TestJoinTokenListAndRevoke covers audit #44 and #45: open tokens are visible
// and can be revoked, by tenant admins only within their tenant.
func TestJoinTokenListAndRevoke(t *testing.T) {
	t.Parallel()
	e := newEnvTweaked(t, false, func(d *Deps) { d.ClusterAdmin = &fakeClusterAdmin{} })
	raiseCommandLevel(t, e, cluster.HardeningCommandLevel)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	put := func(id, role, tenantID string, expiresMs, usedMs int64) {
		t.Helper()
		if err := e.state.Update(ctx, func(tx store.StateTx) error {
			if err := tx.InsertJoinToken(ctx, store.JoinToken{ID: id, SecretHash: "hash-of-secret", Role: role, TenantID: tenantID,
				CreatedMs: now, ExpiresMs: expiresMs, CreatedByUserID: "u1"}); err != nil || usedMs == 0 {
				return err
			}
			return tx.MarkJoinTokenUsed(ctx, id, usedMs, "node")
		}); err != nil {
			t.Fatal(err)
		}
	}
	later := now + time.Hour.Milliseconds()
	put("voter", "voter", "", later, 0)
	put("own", "probe", "default", later, 0)
	put("foreign", "probe", "tenant-b", later, 0)
	put("used", "probe", "default", later, now)
	put("expired", "probe", "default", now-1, 0)

	list := func(path, who string) []string {
		t.Helper()
		res := e.do("GET", path, who, nil)
		if res.code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, res.code, res.body)
		}
		if strings.Contains(string(res.body), "hash-of-secret") {
			t.Error("the response contains the hash of the secret")
		}
		var ids []string
		for _, v := range decode[[]gen.OpenJoinToken](t, res) {
			ids = append(ids, v.Id)
		}
		slices.Sort(ids)
		return ids
	}
	const adminPath, tenantPath = "/api/v1/admin/join-tokens", "/api/v1/probes/join-tokens"
	if got := list(adminPath, platformAdmin); !slices.Equal(got, []string{"foreign", "own", "voter"}) {
		t.Errorf("all open tokens = %v", got)
	}
	if got := list(tenantPath, tenantAdmin); !slices.Equal(got, []string{"own"}) {
		t.Errorf("tokens of the tenant = %v", got)
	}
	for _, id := range []string{"foreign", "voter", "used", "expired", "missing"} {
		if res := e.do("DELETE", tenantPath+"/"+id, tenantAdmin, nil); res.code != http.StatusNotFound {
			t.Errorf("tenant admin revokes %s = %d, want 404", id, res.code)
		}
	}
	if res := e.do("DELETE", tenantPath+"/own", tenantAdmin, nil); res.code != http.StatusNoContent {
		t.Errorf("revoke own = %d %s", res.code, res.body)
	}
	for _, id := range []string{"foreign", "voter"} {
		if res := e.do("DELETE", adminPath+"/"+id, platformAdmin, nil); res.code != http.StatusNoContent {
			t.Errorf("platform admin revokes %s = %d %s", id, res.code, res.body)
		}
	}
	if got := list(adminPath, platformAdmin); len(got) != 0 {
		t.Errorf("open tokens afterwards = %v", got)
	}
}
