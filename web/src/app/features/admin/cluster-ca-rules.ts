// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { ClusterCANode, ClusterCAStatus } from '../../api/gen/model';

/** Number of characters of a fingerprint shown in the list; the full value is in the tooltip. */
const SHORT_FINGERPRINT_LENGTH = 16;

/** Short form of a CA fingerprint for display. */
export function shortFingerprint(fingerprint: string): string {
  return fingerprint.length > SHORT_FINGERPRINT_LENGTH
    ? `${fingerprint.slice(0, SHORT_FINGERPRINT_LENGTH)}…`
    : fingerprint;
}

/** Name for display: the registry name, or the short id until the node registered. */
export function nodeDisplayName(node: Pick<ClusterCANode, 'id' | 'name'>): string {
  return node.name || node.id.slice(0, 8);
}

/**
 * Nodes that have not followed a running rotation yet. While the new CA is only
 * trusted, these are the nodes that do not trust it. Afterwards, and during an
 * abort, every node trusts the active CA already; what counts is whether it
 * signed the certificate of the node.
 */
export function pendingNodes(status: ClusterCAStatus): ClusterCANode[] {
  switch (status.phase) {
    case 'trust':
      return status.nodes.filter((node) => !node.trustsNewCa);
    case 'issue':
    case 'abort': {
      const active = status.cas.find((ca) => ca.state === 'active')?.fingerprint;
      return status.nodes.filter((node) => !active || node.issuerFingerprint !== active);
    }
    default:
      return [];
  }
}
