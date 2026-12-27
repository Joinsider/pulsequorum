// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"net/http"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/store"
)

// TestAssignableNodesOrderAndVisibility: voters come first, then public probes,
// then the caller's private probes; ties are ordered by name and then ID. A
// private probe of another tenant and nodes of unknown roles are not listed.
func TestAssignableNodesOrderAndVisibility(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	putProbe(t, e, store.Node{ID: "pub-b", Name: "same", Role: store.NodeRoleProbe, Region: "eu"})
	putProbe(t, e, store.Node{ID: "pub-a", Name: "same", Role: store.NodeRoleProbe, Capabilities: []string{"icmp"}})
	putProbe(t, e, store.Node{ID: "own-z", Name: "zeta", Role: store.NodeRoleProbe, OwnerTenantID: "default"})
	putProbe(t, e, store.Node{ID: "own-a", Name: "alpha", Role: store.NodeRoleProbe, OwnerTenantID: "default"})
	putProbe(t, e, store.Node{ID: "foreign", Name: "foreign", Role: store.NodeRoleProbe, OwnerTenantID: "tenant-b"})
	if err := e.state.Update(t.Context(), func(tx store.StateTx) error {
		return tx.PutNode(t.Context(), store.Node{ID: "relay-1", Name: "relay", Role: "relay"})
	}); err != nil {
		t.Fatal(err)
	}
	registerClusterNode(t, e, "voter-1", store.NodeRoleVoter)

	res := e.do("GET", "/api/v1/nodes", editor, nil)
	if res.code != http.StatusOK {
		t.Fatalf("list = %d %s", res.code, res.body)
	}
	nodes := decode[[]gen.AssignableNode](t, res)
	var got []string
	for _, n := range nodes {
		got = append(got, n.Id)
	}
	want := []string{"voter-1", "pub-a", "pub-b", "own-a", "own-z"}
	if len(got) != len(want) {
		t.Fatalf("nodes = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("nodes = %v, want %v", got, want)
		}
	}
	for _, n := range nodes {
		switch n.Id {
		case "pub-a":
			if n.Capabilities == nil || len(n.Capabilities) != 1 || n.Capabilities[0] != "icmp" || n.Private || n.Region != nil {
				t.Errorf("pub-a = %+v", n)
			}
		case "pub-b":
			if n.Region == nil || *n.Region != "eu" || n.Capabilities == nil || len(n.Capabilities) != 0 {
				t.Errorf("pub-b = %+v, want region eu and an empty capability list", n)
			}
		case "own-a":
			if !n.Private || n.Role != gen.AssignableNodeRoleProbe {
				t.Errorf("own-a = %+v, want a private probe", n)
			}
		}
	}
}
