// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { ChangeDetectionStrategy, Component, OnInit, inject, signal } from '@angular/core';
import { MatButtonModule } from '@angular/material/button';
import { MatDialog } from '@angular/material/dialog';
import { RouterLink } from '@angular/router';
import { TranslocoDirective } from '@jsverse/transloco';
import { firstValueFrom } from 'rxjs';
import { StatusPagesService } from '../../api/gen/endpoints/status-pages/status-pages.service';
import { StatusPage } from '../../api/gen/model';
import { ConfigService } from '../../core/config/config.service';
import { AuthService } from '../../core/auth/auth.service';
import { confirm } from '../../shared/confirm-dialog';
import { Icon } from '../../shared/icon/icon';
import { PageHeader } from '../../shared/page-header';
import { entryCountOf, publicStatusUrl } from './status-page-rules';

/**
 * Status pages of the tenant with their public address and state. Publishing is
 * for tenant and platform admins; editors may edit and delete. The public link
 * is offered only for published pages.
 */
@Component({
  selector: 'app-status-pages-list',
  imports: [RouterLink, MatButtonModule, PageHeader, Icon, TranslocoDirective],
  template: `
    <ng-container *transloco="let t">
      <app-page-header [title]="t('statusPages.title')">
        @if (auth.canEdit()) {
          <a mat-flat-button routerLink="/status-pages/new">
            <app-icon name="add" />
            {{ t('statusPages.new') }}
          </a>
        }
      </app-page-header>

      @if (actionFailed()) {
        <p class="notice" role="alert">{{ t('statusPages.errors.action') }}</p>
      }

      @if (loadFailed()) {
        <div class="state" role="alert">
          <p>{{ t('statusPages.errors.load') }}</p>
          <button mat-stroked-button type="button" (click)="load()">{{ t('common.retry') }}</button>
        </div>
      } @else if (pages() === null) {
        <p class="state" role="status">{{ t('common.loading') }}</p>
      } @else if (pages()!.length === 0) {
        <div class="state">
          <h2 class="state__title">{{ t('statusPages.empty.title') }}</h2>
          <p>{{ t('statusPages.empty.text') }}</p>
          @if (auth.canEdit()) {
            <a mat-flat-button routerLink="/status-pages/new">
              <app-icon name="add" />
              {{ t('statusPages.new') }}
            </a>
          }
        </div>
      } @else {
        <ul class="list" [attr.aria-label]="t('statusPages.list.label')">
          @for (p of pages(); track p.id) {
            <li class="card">
              <header class="card__head">
                <h2 class="card__title">{{ p.title }}</h2>
                <span class="chip" [class.chip--live]="p.published">
                  <app-icon [name]="p.published ? 'checkCircle' : 'visibilityOff'" size="1rem" />
                  {{ p.published ? t('statusPages.list.published') : t('statusPages.list.draft') }}
                </span>
                <div class="card__actions">
                  @if (p.published) {
                    <a
                      mat-icon-button
                      [href]="addressOf(p)"
                      target="_blank"
                      rel="noopener noreferrer"
                      [attr.aria-label]="t('statusPages.list.openNamed', { name: p.title })"
                    >
                      <app-icon name="openInNew" />
                    </a>
                  }
                  @if (auth.canEdit()) {
                    <a
                      mat-icon-button
                      [routerLink]="['/status-pages', p.id]"
                      [attr.aria-label]="t('statusPages.list.editNamed', { name: p.title })"
                    >
                      <app-icon name="edit" />
                    </a>
                  }
                  @if (auth.canAdmin()) {
                    @if (p.published) {
                      <button
                        mat-icon-button
                        type="button"
                        (click)="setPublished(p, false)"
                        [attr.aria-label]="t('statusPages.list.unpublishNamed', { name: p.title })"
                      >
                        <app-icon name="visibilityOff" />
                      </button>
                    } @else {
                      <button
                        mat-icon-button
                        type="button"
                        (click)="setPublished(p, true)"
                        [attr.aria-label]="t('statusPages.list.publishNamed', { name: p.title })"
                      >
                        <app-icon name="publish" />
                      </button>
                    }
                  }
                  @if (auth.canEdit()) {
                    <button
                      mat-icon-button
                      type="button"
                      (click)="remove(p)"
                      [attr.aria-label]="t('statusPages.list.deleteNamed', { name: p.title })"
                    >
                      <app-icon name="delete" />
                    </button>
                  }
                </div>
              </header>

              <dl class="facts">
                <dt>{{ t('statusPages.list.address') }}</dt>
                <dd>
                  <code>{{ addressOf(p) }}</code>
                </dd>
                <dt>{{ t('statusPages.list.entries') }}</dt>
                <dd>{{ t('statusPages.list.entryCount', { count: entryCount(p) }) }}</dd>
              </dl>
            </li>
          }
        </ul>
      }
    </ng-container>
  `,
  styles: `
    .state,
    .notice {
      margin: 1rem 0;
    }
    .state {
      display: flex;
      flex-direction: column;
      align-items: flex-start;
      gap: 0.75rem;
      color: var(--muted);
    }
    .state__title {
      margin: 0;
      font-size: 1.1rem;
      color: var(--text);
    }
    .notice {
      padding: 0.75rem 1rem;
      color: var(--danger);
      border: 1px solid var(--danger);
      border-radius: 8px;
    }
    .list {
      display: grid;
      gap: 0.75rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .card {
      padding: 1rem;
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: 12px;
    }
    .card__head {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 0.5rem 0.75rem;
    }
    .card__title {
      margin: 0;
      min-width: 0;
      flex: 1 1 10rem;
      font-size: 1.1rem;
      overflow-wrap: anywhere;
    }
    .card__actions {
      display: flex;
      flex-wrap: wrap;
      margin-left: auto;
    }
    .chip {
      display: inline-flex;
      align-items: center;
      gap: 0.25rem;
      padding: 0.125rem 0.5rem;
      font-size: 0.8rem;
      color: var(--muted);
      border: 1px solid var(--border);
      border-radius: 999px;
    }
    .chip--live {
      color: var(--text);
      font-weight: 600;
    }
    .facts {
      display: grid;
      grid-template-columns: max-content 1fr;
      gap: 0.375rem 1rem;
      margin: 0.75rem 0 0;
      font-size: 0.9rem;
    }
    .facts dt {
      color: var(--muted);
    }
    .facts dd {
      min-width: 0;
      margin: 0;
      overflow-wrap: anywhere;
    }
    code {
      font-size: 0.85em;
      overflow-wrap: anywhere;
    }
    @media (max-width: 480px) {
      .facts {
        grid-template-columns: 1fr;
      }
      .facts dt {
        margin-top: 0.25rem;
      }
    }
  `,
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class StatusPagesList implements OnInit {
  private readonly api = inject(StatusPagesService);
  private readonly dialog = inject(MatDialog);
  private readonly config = inject(ConfigService);
  protected readonly auth = inject(AuthService);

  protected readonly pages = signal<StatusPage[] | null>(null);
  protected readonly loadFailed = signal(false);
  protected readonly actionFailed = signal(false);

  ngOnInit(): void {
    void this.load();
  }

  /** Loads the pages sorted by title; retries after an error. */
  protected async load(): Promise<void> {
    this.loadFailed.set(false);
    try {
      const pages = await firstValueFrom(this.api.listStatusPages());
      this.pages.set([...pages].sort((a, b) => a.title.localeCompare(b.title)));
    } catch {
      this.loadFailed.set(true);
    }
  }

  /** Public address of a page on the voter the SPA talks to. */
  protected addressOf(page: StatusPage): string {
    return publicStatusUrl(page.slug, this.config.apiBaseUrl(), globalThis.location?.origin ?? '');
  }

  protected entryCount(page: StatusPage): number {
    return entryCountOf(page);
  }

  /** Publishes or unpublishes after confirmation (tenant and platform admins only). */
  protected async setPublished(page: StatusPage, published: boolean): Promise<void> {
    const ok = await confirm(this.dialog, {
      titleKey: published ? 'statusPages.publish.title' : 'statusPages.unpublish.title',
      messageKey: published ? 'statusPages.publish.message' : 'statusPages.unpublish.message',
      confirmKey: published ? 'statusPages.publish.confirm' : 'statusPages.unpublish.confirm',
      params: { name: page.title },
    });
    if (!ok) {
      return;
    }
    this.actionFailed.set(false);
    try {
      const updated = await firstValueFrom(this.api.setStatusPagePublished(page.id, { published }));
      this.pages.update((ps) => ps?.map((p) => (p.id === updated.id ? updated : p)) ?? null);
    } catch {
      this.actionFailed.set(true);
    }
  }

  /** Deletes a page after confirmation. */
  protected async remove(page: StatusPage): Promise<void> {
    const ok = await confirm(this.dialog, {
      titleKey: 'statusPages.delete.title',
      messageKey: 'statusPages.delete.message',
      confirmKey: 'common.delete',
      danger: true,
      params: { name: page.title },
    });
    if (!ok) {
      return;
    }
    this.actionFailed.set(false);
    try {
      await firstValueFrom(this.api.deleteStatusPage(page.id));
      this.pages.update((ps) => ps?.filter((p) => p.id !== page.id) ?? null);
    } catch {
      this.actionFailed.set(true);
    }
  }
}
