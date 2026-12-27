// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { CdkCopyToClipboard } from '@angular/cdk/clipboard';
import { toSignal } from '@angular/core/rxjs-interop';
import {
  ChangeDetectionStrategy,
  Component,
  OnDestroy,
  ResourceRef,
  computed,
  effect,
  inject,
  input,
  resource,
  signal,
  untracked,
} from '@angular/core';
import { MatButtonModule } from '@angular/material/button';
import { MatDialog } from '@angular/material/dialog';
import { MatFormFieldModule } from '@angular/material/form-field';
import { MatInputModule } from '@angular/material/input';
import { TranslocoDirective, TranslocoService } from '@jsverse/transloco';
import { firstValueFrom } from 'rxjs';
import { MonitorsService } from '../../api/gen/endpoints/monitors/monitors.service';
import { AuthService } from '../../core/auth/auth.service';
import { ConfigService } from '../../core/config/config.service';
import { confirm } from '../../shared/confirm-dialog';
import { Icon } from '../../shared/icon/icon';
import { LocalDatePipe } from '../../shared/local-date.pipe';
import { RelativeTimePipe } from '../../shared/relative-time.pipe';
import { StatusBadge } from '../../shared/status/status-badge';

/** Path of the public push endpoint (ADR 0045, point 4), relative to the API base. */
export const PUSH_PATH = '/api/v1/push/';

/**
 * Absolute push URL for a token. `apiBase` is the node the SPA talks to, or ''
 * for the page's own origin; a relative base resolves against `location.origin`.
 */
export function pushUrl(apiBase: string, token: string): string {
  return new URL(`${apiBase}${PUSH_PATH}${encodeURIComponent(token)}`, location.origin).href;
}

/** Example for a sender: retries cover short network interruptions (ADR 0045). */
export function pushCurlExample(url: string): string {
  return `curl -fsS --retry 3 "${url}"`;
}

/**
 * Push state of a push monitor (ADR 0045) on the monitor detail page: whether a
 * push URL exists, the last ping, and creating or replacing the URL.
 *
 * The token is a secret. It exists only in the {@link createdUrl} signal of this
 * component, is shown once and is dropped when the monitor changes or the
 * component is destroyed. It is never stored, logged or put into the route.
 */
@Component({
  selector: 'app-push-section',
  imports: [
    CdkCopyToClipboard,
    LocalDatePipe,
    MatButtonModule,
    MatFormFieldModule,
    MatInputModule,
    Icon,
    RelativeTimePipe,
    StatusBadge,
    TranslocoDirective,
  ],
  templateUrl: './push-section.html',
  styleUrl: './push-section.scss',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class PushSection implements OnDestroy {
  private readonly api = inject(MonitorsService);
  private readonly config = inject(ConfigService);
  private readonly dialog = inject(MatDialog);
  protected readonly auth = inject(AuthService);
  private readonly transloco = inject(TranslocoService);
  /** Active UI language; dates follow a language change at runtime. */
  protected readonly lang = toSignal(this.transloco.langChanges$, {
    initialValue: this.transloco.getActiveLang(),
  });

  readonly monitorId = input.required<string>();

  protected readonly pushRes = resource({
    params: () => this.monitorId() || undefined,
    loader: ({ params: id }) => firstValueFrom(this.api.getMonitorPush(id)),
  });
  protected readonly push = computed(() => valueOf(this.pushRes));

  /** Full push URL of a token created in this view; null when none is shown. */
  protected readonly createdUrl = signal<string | null>(null);
  protected readonly example = computed(() => {
    const url = this.createdUrl();
    return url ? pushCurlExample(url) : '';
  });
  protected readonly busy = signal(false);
  protected readonly actionFailed = signal(false);
  protected readonly copied = signal(false);

  constructor() {
    // A token of one monitor must never show up on another monitor's page.
    effect(() => {
      this.monitorId();
      untracked(() => this.forgetToken());
    });
  }

  /** Reloads the push state; the page calls this when it reloads the monitor. */
  reload(): void {
    this.pushRes.reload();
  }

  /**
   * Creates the push URL, or replaces an existing one after confirmation. The
   * old URL stops working at once on the server, so nothing changes on cancel.
   */
  protected async create(): Promise<void> {
    if (this.busy()) {
      return;
    }
    if (this.push()?.hasToken) {
      const confirmed = await confirm(this.dialog, {
        titleKey: 'monitorDetail.push.replace.title',
        messageKey: 'monitorDetail.push.replace.message',
        confirmKey: 'monitorDetail.push.replace.confirm',
        danger: true,
      });
      if (!confirmed) {
        return;
      }
    }
    this.busy.set(true);
    this.actionFailed.set(false);
    this.copied.set(false);
    try {
      const res = await firstValueFrom(this.api.createPushToken(this.monitorId()));
      this.createdUrl.set(pushUrl(this.config.apiBaseUrl(), res.token));
      this.pushRes.reload();
    } catch {
      // The error is not logged: the request body and the response carry the token.
      this.actionFailed.set(true);
    } finally {
      this.busy.set(false);
    }
  }

  protected onCopied(ok: boolean): void {
    this.copied.set(ok);
  }

  /** Hides the URL. It cannot be shown again; a new one has to be created. */
  protected close(): void {
    this.forgetToken();
  }

  ngOnDestroy(): void {
    this.forgetToken();
  }

  private forgetToken(): void {
    this.createdUrl.set(null);
    this.copied.set(false);
  }
}

/** Value of a resource, or undefined while loading or after an error (value() throws then). */
function valueOf<T>(res: ResourceRef<T>): T | undefined {
  return res.hasValue() ? res.value() : undefined;
}
