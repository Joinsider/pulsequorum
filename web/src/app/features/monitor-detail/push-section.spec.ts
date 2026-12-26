// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { signal } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { MatDialog } from '@angular/material/dialog';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { Observable, of, throwError } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MonitorsService } from '../../api/gen/endpoints/monitors/monitors.service';
import { MonitorPush } from '../../api/gen/model';
import { AuthService } from '../../core/auth/auth.service';
import { ConfigService } from '../../core/config/config.service';
import { PushSection, pushCurlExample, pushUrl } from './push-section';

const NO_TOKEN: MonitorPush = { hasToken: false };
const WITH_TOKEN_DOWN: MonitorPush = {
  hasToken: true,
  tokenCreatedAt: '2026-12-01T08:00:00Z',
  lastPushAt: '2026-12-26T06:00:00Z',
  lastStatus: 'down',
  lastMessage: 'backup failed',
};
const TOKEN = 'ucp_test-token_123';
const API_BASE = 'https://node-a.example';
const URL_OF_TOKEN = `${API_BASE}/api/v1/push/${TOKEN}`;

interface Setup {
  push?: () => Observable<MonitorPush>;
  createToken?: () => Observable<{ token: string }>;
  canEdit?: boolean;
  /** Answer of the confirmation dialog. */
  confirmed?: boolean;
}

describe('PushSection', () => {
  let fixture: ComponentFixture<PushSection> | undefined;
  let getMonitorPush: ReturnType<typeof vi.fn>;
  let createPushToken: ReturnType<typeof vi.fn>;
  let dialogOpen: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    TestBed.resetTestingModule();
  });

  afterEach(() => {
    fixture?.destroy();
    fixture = undefined;
    vi.restoreAllMocks();
  });

  function create({
    push = () => of(NO_TOKEN),
    createToken = () => of({ token: TOKEN }),
    canEdit = true,
    confirmed = true,
  }: Setup = {}): ComponentFixture<PushSection> {
    getMonitorPush = vi.fn(push);
    createPushToken = vi.fn(createToken);
    dialogOpen = vi.fn(() => ({ afterClosed: () => of(confirmed) }));

    TestBed.configureTestingModule({
      imports: [
        PushSection,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        { provide: MonitorsService, useValue: { getMonitorPush, createPushToken } },
        { provide: ConfigService, useValue: { apiBaseUrl: () => API_BASE } },
        { provide: AuthService, useValue: { canEdit: signal(canEdit).asReadonly() } },
        { provide: MatDialog, useValue: { open: dialogOpen } },
      ],
    });
    fixture = TestBed.createComponent(PushSection);
    fixture.componentRef.setInput('monitorId', 'm1');
    fixture.detectChanges();
    return fixture;
  }

  async function settle(f: ComponentFixture<PushSection>): Promise<HTMLElement> {
    for (let i = 0; i < 5; i++) {
      await f.whenStable();
      f.detectChanges();
    }
    return f.nativeElement as HTMLElement;
  }

  function button(root: HTMLElement, text: string): HTMLButtonElement | undefined {
    return Array.from(root.querySelectorAll('button')).find((b) => b.textContent?.includes(text));
  }

  function urlField(root: HTMLElement): HTMLInputElement | null {
    return root.querySelector<HTMLInputElement>('[data-testid="push-url"]');
  }

  it('asks for the push state of the monitor', async () => {
    const f = create();
    await settle(f);

    expect(getMonitorPush).toHaveBeenCalledWith('m1');
  });

  it('shows that no push URL exists and no ping has arrived yet', async () => {
    const f = create({ push: () => of(NO_TOKEN) });
    const root = await settle(f);

    expect(root.textContent).toContain('monitorDetail.push.none');
    expect(root.textContent).toContain('monitorDetail.push.noPush');
    expect(button(root, 'monitorDetail.push.create')).toBeDefined();
    expect(button(root, 'monitorDetail.push.replace.button')).toBeUndefined();
  });

  it('shows the creation date and the last ping, down with its message, for an existing token', async () => {
    const f = create({ push: () => of(WITH_TOKEN_DOWN) });
    const root = await settle(f);

    expect(root.textContent).toContain('monitorDetail.push.existsSince');
    expect(root.textContent).toContain('status.DOWN');
    expect(root.textContent).toContain('backup failed');
    expect(root.textContent).not.toContain('monitorDetail.push.noPush');
    expect(button(root, 'monitorDetail.push.replace.button')).toBeDefined();
    expect(button(root, 'monitorDetail.push.create')).toBeUndefined();
  });

  it('shows the last ping as up when the sender reported up', async () => {
    const f = create({
      push: () =>
        of({
          hasToken: true,
          tokenCreatedAt: '2026-12-01T08:00:00Z',
          lastStatus: 'up',
          lastPushAt: '2026-12-26T06:00:00Z',
        }),
    });
    const root = await settle(f);

    expect(root.textContent).toContain('status.UP');
    expect(root.textContent).not.toContain('status.DOWN');
  });

  it('creates the URL, shows it once with the curl example and reloads the state', async () => {
    const f = create();
    const root = await settle(f);

    button(root, 'monitorDetail.push.create')?.click();
    await settle(f);

    expect(createPushToken).toHaveBeenCalledWith('m1');
    expect(dialogOpen).not.toHaveBeenCalled();
    expect(urlField(root)?.value).toBe(URL_OF_TOKEN);
    expect(urlField(root)?.readOnly).toBe(true);
    expect(root.querySelector('[data-testid="push-example"]')?.textContent).toBe(
      `curl -fsS --retry 3 "${URL_OF_TOKEN}"`,
    );
    expect(root.textContent).toContain('monitorDetail.push.onceOnly');
    expect(root.querySelector('[aria-live="polite"] [data-testid="push-created"]')).not.toBeNull();
    expect(getMonitorPush).toHaveBeenCalledTimes(2);
  });

  it('keeps the token out of storage', async () => {
    const setItem = vi.spyOn(Storage.prototype, 'setItem');
    const f = create();
    const root = await settle(f);

    button(root, 'monitorDetail.push.create')?.click();
    await settle(f);

    expect(urlField(root)?.value).toBe(URL_OF_TOKEN);
    expect(setItem).not.toHaveBeenCalled();
    expect(window.location.href).not.toContain(TOKEN);
  });

  it('hides the URL when the user closes it, and it cannot be shown again', async () => {
    const f = create();
    const root = await settle(f);

    button(root, 'monitorDetail.push.create')?.click();
    await settle(f);
    button(root, 'monitorDetail.push.close')?.click();
    await settle(f);

    expect(urlField(root)).toBeNull();
    expect(root.querySelector('[data-testid="push-created"]')).toBeNull();
  });

  it('asks for confirmation before replacing and creates a new token when confirmed', async () => {
    const f = create({ push: () => of(WITH_TOKEN_DOWN), confirmed: true });
    const root = await settle(f);

    button(root, 'monitorDetail.push.replace.button')?.click();
    await settle(f);

    expect(dialogOpen).toHaveBeenCalledOnce();
    expect(createPushToken).toHaveBeenCalledWith('m1');
    expect(urlField(root)?.value).toBe(URL_OF_TOKEN);
  });

  it('does nothing when the replacement is cancelled', async () => {
    const f = create({ push: () => of(WITH_TOKEN_DOWN), confirmed: false });
    const root = await settle(f);

    button(root, 'monitorDetail.push.replace.button')?.click();
    await settle(f);

    expect(dialogOpen).toHaveBeenCalledOnce();
    expect(createPushToken).not.toHaveBeenCalled();
    expect(urlField(root)).toBeNull();
  });

  it('hides the create and replace buttons from viewers but still shows the state', async () => {
    const f = create({ push: () => of(WITH_TOKEN_DOWN), canEdit: false });
    const root = await settle(f);

    expect(root.querySelector('button')).toBeNull();
    expect(root.textContent).toContain('backup failed');
  });

  it('shows an error when the URL could not be created and shows no URL', async () => {
    const f = create({
      createToken: () => throwError(() => new HttpErrorResponse({ status: 500 })),
    });
    const root = await settle(f);

    button(root, 'monitorDetail.push.create')?.click();
    await settle(f);

    const alert = root.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain('monitorDetail.errors.action');
    expect(urlField(root)).toBeNull();
    expect(button(root, 'monitorDetail.push.create')?.disabled).toBe(false);
  });

  it('shows an error with retry when the push state could not be loaded', async () => {
    const f = create({
      push: () => throwError(() => new HttpErrorResponse({ status: 500 })),
    });
    const root = await settle(f);

    expect(root.querySelector('[role="alert"]')?.textContent).toContain(
      'monitorDetail.errors.section',
    );
    expect(button(root, 'common.retry')).toBeDefined();
  });
});

describe('pushUrl', () => {
  it.each([
    ['https://node-a.example', 'https://node-a.example/api/v1/push/t1'],
    ['https://node-a.example:8443', 'https://node-a.example:8443/api/v1/push/t1'],
    ['', `${location.origin}/api/v1/push/t1`],
  ])('builds the absolute URL for base %j', (base, expected) => {
    expect(pushUrl(base, 't1')).toBe(expected);
  });

  it('builds the example with a retry for the URL', () => {
    expect(pushCurlExample('https://x.example/api/v1/push/t')).toBe(
      'curl -fsS --retry 3 "https://x.example/api/v1/push/t"',
    );
  });
});
