// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  OnInit,
  computed,
  inject,
  signal,
} from '@angular/core';
import { toSignal } from '@angular/core/rxjs-interop';
import { MatButtonModule } from '@angular/material/button';
import { TranslocoDirective, TranslocoService } from '@jsverse/transloco';
import { firstValueFrom } from 'rxjs';
import { ClusterService } from '../../api/gen/endpoints/cluster/cluster.service';
import { ClusterCAStatus } from '../../api/gen/model';
import { LocalDatePipe } from '../../shared/local-date.pipe';
import { clusterErrorKey, statusOf } from './cluster-rules';
import { nodeDisplayName, pendingNodes, shortFingerprint } from './cluster-ca-rules';

/** Interval of the background reload while the tab is visible. */
const RELOAD_INTERVAL_MS = 10_000;

/**
 * "Cluster CA" on the cluster page (ADR 0039, section 5): phase, CAs, nodes that
 * have not followed a rotation yet, and blockers. Read-only; rotations are
 * started on a voter with `pulsequorum admin ca`.
 */
@Component({
  selector: 'app-cluster-ca-section',
  imports: [LocalDatePipe, MatButtonModule, TranslocoDirective],
  templateUrl: './cluster-ca-section.html',
  styleUrl: './cluster-ca-section.scss',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class ClusterCaSection implements OnInit {
  private readonly api = inject(ClusterService);
  private readonly destroyRef = inject(DestroyRef);
  private readonly transloco = inject(TranslocoService);
  /** Active UI language; dates follow a language change at runtime. */
  protected readonly lang = toSignal(this.transloco.langChanges$, {
    initialValue: this.transloco.getActiveLang(),
  });

  /** Last successful read; kept during reloads and after a failed poll. */
  protected readonly status = signal<ClusterCAStatus | null>(null);
  protected readonly loading = signal(true);
  /** Translation key of a failed read, or null. */
  protected readonly loadError = signal<string | null>(null);

  protected readonly pending = computed(() => {
    const s = this.status();
    return s ? pendingNodes(s) : [];
  });

  private loadInFlight = false;

  ngOnInit(): void {
    void this.load();
    const timer = setInterval(() => {
      if (document.visibilityState === 'visible') {
        void this.load();
      }
    }, RELOAD_INTERVAL_MS);
    this.destroyRef.onDestroy(() => clearInterval(timer));
  }

  /** Reloads the CA state. Skips the call if one is already running. */
  protected async load(): Promise<void> {
    if (this.loadInFlight) {
      return;
    }
    this.loadInFlight = true;
    try {
      this.status.set(await firstValueFrom(this.api.getClusterCA()));
      this.loadError.set(null);
    } catch (err) {
      this.loadError.set(clusterErrorKey(statusOf(err)));
    } finally {
      this.loadInFlight = false;
      this.loading.set(false);
    }
  }

  protected short(fingerprint: string): string {
    return shortFingerprint(fingerprint);
  }

  protected nodeName(node: { id: string; name: string }): string {
    return nodeDisplayName(node);
  }
}
