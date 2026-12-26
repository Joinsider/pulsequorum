// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"testing"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

func mldsaCA(t *testing.T) *pki.CA {
	t.Helper()
	ca, err := pki.NewCA(caTestCluster, pki.MLDSA65, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// ADR 0048, 4: voters below level 15 reject an ML-DSA CA, so the command
// carries that level and has no effect before the cluster reached it.
func TestMLDSACANeedsItsCommandLevel(t *testing.T) {
	t.Parallel()
	active, key := testCA(t, caTestCluster)
	next := mldsaCA(t)
	cmd := addCmd("add-mldsa", next, key)
	if cmd.GetVersion() != MLDSACommandLevel {
		t.Errorf("version = %d, want %d", cmd.GetVersion(), MLDSACommandLevel)
	}
	if v := addCmd("add-ecdsa", active, key).GetVersion(); v != CARotationCommandLevel {
		t.Errorf("version with ECDSA = %d, want %d", v, CARotationCommandLevel)
	}

	r := newCAReplica(t, MLDSACommandLevel-1, active, key)
	// A command with a forged lower version must not get past the gate either.
	forged := addCmd("add-forged", next, key)
	forged.Version = CARotationCommandLevel
	for _, c := range []*pb.Command{cmd, forged} {
		if res := r.apply(c, 2000); res.Err == nil {
			t.Errorf("%s applied below its command level", c.GetRequestId())
		}
	}
	if n := len(rotationCAs(t, r)); n != 1 {
		t.Fatalf("%d CAs below the level, want 1", n)
	}

	expectErr(t, r.apply(NewSetFeatureLevel("level-15", MLDSACommandLevel), 2500), nil)
	expectErr(t, r.apply(addCmd("add-again", next, key), 3000), nil)
	expectErr(t, r.apply(activateCmd("activate", caFingerprint(next)), 4000), nil)
	expectErr(t, r.apply(removeCmd("remove", caFingerprint(active)), 5000), nil)
	// And back to ECDSA.
	back, backKey := testCA(t, caTestCluster)
	expectErr(t, r.apply(addCmd("add-back", back, backKey), 6000), nil)
}
