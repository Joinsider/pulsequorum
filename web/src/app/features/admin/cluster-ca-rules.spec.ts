// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { describe, expect, it } from 'vitest';
import { ClusterCANode, ClusterCAStatus, ClusterCAStatusPhase } from '../../api/gen/model';
import { nodeDisplayName, pendingNodes, shortFingerprint } from './cluster-ca-rules';

const FOLLOWED: ClusterCANode = {
  id: 'n-voter-1111111111',
  name: 'berlin-1',
  role: 'voter',
  reachable: true,
  trustsNewCa: true,
};
const LAGGING: ClusterCANode = {
  id: 'n-voter-2222222222',
  name: 'cologne-1',
  role: 'voter',
  reachable: true,
  trustsNewCa: false,
};

function statusOf(phase: ClusterCAStatusPhase, nodes: ClusterCANode[]): ClusterCAStatus {
  return { phase, emergency: false, manual: false, cas: [], nodes, blockers: [] };
}

describe('shortFingerprint', () => {
  it.each([
    ['sha256:0123456789abcdef0123', 'sha256:012345678…'],
    ['abc', 'abc'],
    ['0123456789abcdef', '0123456789abcdef'],
  ])('shortens %s to %s', (input, want) => {
    expect(shortFingerprint(input)).toBe(want);
  });
});

describe('nodeDisplayName', () => {
  it('prefers the registry name', () => {
    expect(nodeDisplayName(FOLLOWED)).toBe('berlin-1');
  });

  it('falls back to the short id', () => {
    expect(nodeDisplayName({ id: 'n-voter-1111111111', name: '' })).toBe('n-voter-');
  });
});

describe('pendingNodes', () => {
  const cas: ClusterCAStatus['cas'] = [
    { fingerprint: 'active-ca', state: 'active', notAfter: '', createdAt: '' },
    { fingerprint: 'other-ca', state: 'previous', notAfter: '', createdAt: '' },
  ];
  const renewed: ClusterCANode = { ...FOLLOWED, issuerFingerprint: 'active-ca' };
  const oldCertificate: ClusterCANode = { ...FOLLOWED, issuerFingerprint: 'other-ca' };
  const unknown: ClusterCANode = { ...LAGGING, reachable: false };

  it('lists the nodes that do not trust the new CA during trust', () => {
    expect(pendingNodes(statusOf('trust', [FOLLOWED, LAGGING]))).toEqual([LAGGING]);
  });

  it.each<[ClusterCAStatusPhase]>([['issue'], ['abort']])(
    'lists the nodes without a certificate of the active CA during %s, even if they trust it',
    (phase) => {
      const status = { ...statusOf(phase, [renewed, oldCertificate, unknown]), cas };
      expect(pendingNodes(status)).toEqual([oldCertificate, unknown]);
    },
  );

  it('is empty without a rotation', () => {
    expect(pendingNodes(statusOf('none', [FOLLOWED, LAGGING]))).toEqual([]);
  });
});
