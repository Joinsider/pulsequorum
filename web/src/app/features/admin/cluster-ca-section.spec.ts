// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { TranslocoService, TranslocoTestingModule } from '@jsverse/transloco';
import { of, Subject, throwError } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ClusterService } from '../../api/gen/endpoints/cluster/cluster.service';
import { ClusterCAStatus } from '../../api/gen/model';
import { ClusterCaSection } from './cluster-ca-section';

const ACTIVE_CA = {
  fingerprint: 'sha256:bbbb2222cccc3333dddd',
  state: 'active' as const,
  notAfter: '2036-01-01T00:00:00Z',
  createdAt: '2026-06-01T00:00:00Z',
};
const PREVIOUS_CA = {
  fingerprint: 'sha256:aaaa1111eeee4444ffff',
  state: 'previous' as const,
  notAfter: '2031-01-02T03:04:05Z',
  createdAt: '2026-01-01T00:00:00Z',
};

const IDLE: ClusterCAStatus = {
  phase: 'none',
  emergency: false,
  manual: false,
  cas: [ACTIVE_CA],
  nodes: [
    {
      id: 'n-voter-1111111111',
      name: 'berlin-1',
      role: 'voter',
      reachable: true,
      trustsNewCa: true,
    },
  ],
  blockers: [],
};

const TRUST: ClusterCAStatus = {
  phase: 'trust',
  emergency: false,
  manual: true,
  phaseSince: '2026-12-20T10:00:00Z',
  cas: [ACTIVE_CA, PREVIOUS_CA],
  nodes: [
    {
      id: 'n-voter-1111111111',
      name: 'berlin-1',
      role: 'voter',
      reachable: true,
      issuerFingerprint: 'sha256:aaaa1111eeee4444ffff',
      trustsNewCa: true,
    },
    { id: 'n-probe-2222222222', name: '', role: 'probe', reachable: false, trustsNewCa: false },
  ],
  blockers: ['probe n-probe- is not reachable'],
};

describe('ClusterCaSection', () => {
  let fixture: ComponentFixture<ClusterCaSection> | undefined;

  beforeEach(() => {
    TestBed.resetTestingModule();
  });

  afterEach(() => {
    fixture?.destroy();
    fixture = undefined;
  });

  function create(
    getClusterCA: ReturnType<typeof vi.fn>,
    lang = 'en',
  ): ComponentFixture<ClusterCaSection> {
    TestBed.configureTestingModule({
      imports: [
        ClusterCaSection,
        TranslocoTestingModule.forRoot({
          langs: { en: {}, de: {} },
          translocoConfig: { availableLangs: ['en', 'de'], defaultLang: 'en' },
        }),
      ],
      providers: [{ provide: ClusterService, useValue: { getClusterCA } }],
    });
    TestBed.inject(TranslocoService).setActiveLang(lang);
    fixture = TestBed.createComponent(ClusterCaSection);
    return fixture;
  }

  async function settle(f: ComponentFixture<ClusterCaSection>): Promise<HTMLElement> {
    await f.whenStable();
    f.detectChanges();
    return f.nativeElement as HTMLElement;
  }

  it('shows the idle state with the active CA and no rotation details', async () => {
    const getClusterCA = vi.fn(() => of(IDLE));
    const f = create(getClusterCA);
    f.detectChanges();
    const root = await settle(f);

    expect(getClusterCA).toHaveBeenCalledOnce();
    expect(root.querySelector('[data-testid="cluster-ca-phase"]')?.textContent).toContain(
      'admin.cluster.ca.phase.none',
    );
    const items = root.querySelectorAll('[data-testid="cluster-ca-item"]');
    expect(items).toHaveLength(1);
    expect(items[0]?.textContent).toContain('sha256:bbbb2222c…');
    expect(items[0]?.textContent).toContain('admin.cluster.ca.state.active');
    expect(root.querySelector('[data-testid="cluster-ca-pending-none"]')).toBeNull();
    expect(root.querySelector('[data-testid="cluster-ca-emergency"]')).toBeNull();
    expect(root.querySelector('[data-testid="cluster-ca-manual"]')).toBeNull();
  });

  it('shows the phase, the CAs by short fingerprint and state, and the nodes that have not followed', async () => {
    const f = create(vi.fn(() => of(TRUST)));
    f.detectChanges();
    const root = await settle(f);

    expect(root.querySelector('[data-testid="cluster-ca-phase"]')?.textContent).toContain(
      'admin.cluster.ca.phase.trust',
    );
    expect(root.querySelector('[data-testid="cluster-ca-manual"]')).not.toBeNull();
    expect(root.querySelector('[data-testid="cluster-ca-phase"] time')).not.toBeNull();

    const cas = root.querySelectorAll('[data-testid="cluster-ca-item"]');
    expect(cas).toHaveLength(2);
    expect(cas[1]?.textContent).toContain('sha256:aaaa1111e…');
    expect(cas[1]?.textContent).toContain('admin.cluster.ca.state.previous');
    // The full fingerprint is only in the tooltip.
    expect(cas[1]?.querySelector('code')?.getAttribute('title')).toBe(PREVIOUS_CA.fingerprint);

    const pending = root.querySelectorAll('[data-testid="cluster-ca-pending-node"]');
    expect(pending).toHaveLength(1);
    expect(pending[0]?.textContent).toContain('n-probe');
    expect(pending[0]?.textContent).toContain('admin.cluster.ca.unreachable');
    expect(pending[0]?.textContent).toContain('admin.cluster.ca.signedByUnknown');
  });

  it('shows the signature algorithm of each CA next to its state', async () => {
    const f = create(
      vi.fn(() =>
        of({
          ...TRUST,
          cas: [
            { ...ACTIVE_CA, algorithm: 'ml-dsa-65' as const },
            { ...PREVIOUS_CA, algorithm: 'ecdsa-p256' as const },
          ],
        }),
      ),
    );
    f.detectChanges();
    const root = await settle(f);

    const items = root.querySelectorAll('[data-testid="cluster-ca-item"]');
    expect(items).toHaveLength(2);
    const first = items[0]?.querySelector('[data-testid="cluster-ca-algorithm"]');
    const second = items[1]?.querySelector('[data-testid="cluster-ca-algorithm"]');
    expect(first?.textContent).toContain('admin.cluster.ca.algorithm.ml-dsa-65');
    expect(first?.classList).toContain('chip');
    expect(second?.textContent).toContain('admin.cluster.ca.algorithm.ecdsa-p256');
    expect(second?.classList).toContain('chip');
  });

  it('shows no algorithm chip when the algorithm of a CA is absent', async () => {
    const f = create(vi.fn(() => of(IDLE)));
    f.detectChanges();
    const root = await settle(f);

    expect(root.querySelectorAll('[data-testid="cluster-ca-item"]')).toHaveLength(1);
    expect(root.querySelector('[data-testid="cluster-ca-algorithm"]')).toBeNull();
  });

  it('lists the blockers of the next step', async () => {
    const f = create(vi.fn(() => of(TRUST)));
    f.detectChanges();
    const root = await settle(f);

    const blockers = root.querySelectorAll('.blockers li');
    expect(blockers).toHaveLength(1);
    expect(blockers[0]?.textContent).toContain('probe n-probe- is not reachable');
  });

  it('marks an emergency rotation', async () => {
    const f = create(vi.fn(() => of({ ...TRUST, emergency: true })));
    f.detectChanges();
    const root = await settle(f);

    expect(root.querySelector('[data-testid="cluster-ca-emergency"]')?.textContent).toContain(
      'admin.cluster.ca.emergency',
    );
  });

  it('points to the CLI for changes and offers no write action', async () => {
    const f = create(vi.fn(() => of(TRUST)));
    f.detectChanges();
    const root = await settle(f);

    expect(root.querySelector('.ca__hint code')?.textContent).toBe('pulsequorum admin ca');
    expect(root.querySelectorAll('button')).toHaveLength(0);
  });

  it('shows an error with a retry when the state cannot be loaded', async () => {
    const getClusterCA = vi.fn(() =>
      throwError(() => new HttpErrorResponse({ status: 503, error: undefined })),
    );
    const f = create(getClusterCA);
    f.detectChanges();
    const root = await settle(f);

    expect(root.querySelector('[role="alert"]')?.textContent).toContain('admin.error.unavailable');
    expect(root.querySelector('[data-testid="cluster-ca-item"]')).toBeNull();
    expect(root.querySelector('[data-testid="cluster-ca-phase"]')).toBeNull();
  });

  it('shows the CA expiry date in the German UI language', async () => {
    // Local noon keeps the calendar day the same in every time zone.
    const expiry = new Date(2036, 11, 24, 12, 0, 0).toISOString();
    const f = create(
      vi.fn(() => of({ ...IDLE, cas: [{ ...ACTIVE_CA, notAfter: expiry }] })),
      'de',
    );
    f.detectChanges();
    const root = await settle(f);

    expect(root.querySelector('[data-testid="cluster-ca-item"] time')?.textContent).toBe(
      '24.12.2036',
    );
  });

  it('shows the loading state until the first answer arrives', async () => {
    const f = create(vi.fn(() => new Subject<ClusterCAStatus>()));
    f.detectChanges();
    const root = await settle(f);

    expect(root.querySelector('output.state')?.textContent).toContain('common.loading');
  });
});
