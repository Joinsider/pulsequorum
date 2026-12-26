// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { signal } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { MatDialog } from '@angular/material/dialog';
import { provideRouter } from '@angular/router';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { of } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MaintenanceWindow } from '../../api/gen/model';
import { AuthService } from '../../core/auth/auth.service';
import { MaintenanceList } from './maintenance-list';

const ONCE: MaintenanceWindow = {
  id: 'mw-once',
  name: 'Database patch',
  description: 'Kernel and engine update',
  active: true,
  inProgress: true,
  monitorIds: ['m1'],
  schedule: {
    kind: 'once',
    timezone: 'Pacific/Kiritimati',
    startsAt: '2026-07-01T10:00:00Z',
    endsAt: '2026-07-01T12:00:00Z',
  },
  nextStart: '2026-07-01T10:00:00Z',
  createdAt: '2026-01-01T00:00:00Z',
} as MaintenanceWindow;

const WEEKLY: MaintenanceWindow = {
  id: 'mw-weekly',
  name: 'Backups',
  active: false,
  monitorIds: [],
  schedule: { kind: 'recurring', timezone: 'UTC', cron: '0 3 * * 0', durationMinutes: 45 },
  createdAt: '2026-01-01T00:00:00Z',
} as MaintenanceWindow;

const MONITORS = {
  items: [
    { id: 'm1', name: 'Web' },
    { id: 'm2', name: 'API' },
  ],
  nextCursor: null,
};

describe('MaintenanceList', () => {
  let fixture: ComponentFixture<MaintenanceList>;
  let http: HttpTestingController;
  let canEdit: ReturnType<typeof signal<boolean>>;
  let answer: boolean;
  let dialogOpen: ReturnType<typeof vi.fn>;

  function start(): void {
    fixture = TestBed.createComponent(MaintenanceList);
    fixture.detectChanges();
  }

  /** Answers the window and monitor requests of the initial load. */
  async function loadWith(windows: MaintenanceWindow[]): Promise<void> {
    await settle();
    http.expectOne({ method: 'GET', url: '/api/v1/maintenance' }).flush(windows);
    http.expectOne((r) => r.url === '/api/v1/monitors').flush(MONITORS);
    await settle();
  }

  async function settle(): Promise<void> {
    for (let i = 0; i < 10; i++) {
      await Promise.resolve();
    }
    fixture.detectChanges();
  }

  function el(): HTMLElement {
    return fixture.nativeElement as HTMLElement;
  }

  function text(): string {
    return el().textContent ?? '';
  }

  beforeEach(() => {
    canEdit = signal(true);
    answer = true;
    dialogOpen = vi.fn((_dialog: unknown, _config?: unknown) => ({
      afterClosed: () => of(answer),
    }));
    TestBed.configureTestingModule({
      imports: [
        MaintenanceList,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        provideRouter([]),
        { provide: AuthService, useValue: { canEdit: canEdit.asReadonly() } },
        { provide: MatDialog, useValue: { open: dialogOpen } },
      ],
    });
    http = TestBed.inject(HttpTestingController);
  });

  afterEach(() => {
    TestBed.resetTestingModule();
    http.verify();
  });

  it('shows the loading text until the windows arrive', () => {
    start();

    expect(text()).toContain('common.loading');
    http.expectOne({ method: 'GET', url: '/api/v1/maintenance' }).flush([]);
    http.expectOne((r) => r.url === '/api/v1/monitors').flush(MONITORS);
  });

  it('shows the error with a retry, and loads again on retry', async () => {
    start();
    await settle();
    http
      .expectOne({ method: 'GET', url: '/api/v1/maintenance' })
      .flush({}, { status: 500, statusText: 'Internal Server Error' });
    http.expectOne((r) => r.url === '/api/v1/monitors').flush(MONITORS);
    await settle();

    expect(el().querySelector('[role="alert"]')?.textContent).toContain('common.error');
    [...el().querySelectorAll('button')]
      .find((b) => b.textContent.includes('common.retry'))
      ?.click();
    await loadWith([]);

    expect(text()).toContain('common.empty');
  });

  it('offers the first window in the empty state to editors only', async () => {
    start();
    await loadWith([]);

    expect(text()).toContain('common.empty');
    expect(el().querySelector('a[href="/maintenance/new"]')).not.toBeNull();

    canEdit.set(false);
    fixture.detectChanges();
    expect(el().querySelector('a[href="/maintenance/new"]')).toBeNull();
  });

  it('lists the windows sorted by name with their state chips and descriptions', async () => {
    start();
    await loadWith([ONCE, WEEKLY]);

    const titles = [...el().querySelectorAll('.card__title')].map((t) => t.textContent.trim());
    expect(titles).toEqual(['Backups', 'Database patch']);
    expect(text()).toContain('maintenance.list.inProgress');
    expect(text()).toContain('maintenance.list.disabled');
    expect(text()).toContain('maintenance.list.recurring');
    expect(text()).toContain('maintenance.list.once');
    expect(text()).toContain('Kernel and engine update');
  });

  it('shows the start and end of a one-time window with its zone and the local time', async () => {
    start();
    await loadWith([ONCE]);

    expect(text()).toContain('2026');
    expect(text()).toContain('Pacific/Kiritimati');
    expect(text()).toContain('maintenance.list.yourTime');
  });

  it('shows the cron pattern, the duration and the zone of a recurring window', async () => {
    start();
    await loadWith([WEEKLY]);

    expect(el().querySelector('code')?.textContent).toBe('0 3 * * 0');
    expect(text()).toContain('maintenance.list.recurringMeta');
    expect(text()).not.toContain('maintenance.list.yourTime');
  });

  it('names the affected monitors, the unknown ones and all monitors for an empty list', async () => {
    start();
    await loadWith([
      { ...ONCE, monitorIds: ['m1', 'gone'] },
      { ...WEEKLY, id: 'mw-all', name: 'Everything', monitorIds: [] },
    ]);

    expect(text()).toContain('Web, maintenance.list.unknownMonitor');
    expect(text()).toContain('maintenance.list.allMonitors');
  });

  it('counts the monitors beyond the first three', async () => {
    start();
    await loadWith([{ ...ONCE, monitorIds: ['m1', 'm2', 'x', 'y', 'z'] }]);

    expect(text()).toContain('Web, API, maintenance.list.unknownMonitor');
    expect(text()).toContain('maintenance.list.moreMonitors');
  });

  it('shows the next start with its relative time, or that there is none', async () => {
    start();
    await loadWith([ONCE, { ...WEEKLY, nextStart: undefined }]);

    expect(text()).toContain('2026');
    expect(text()).toContain('maintenance.list.noNextStart');
  });

  it('deletes a window after confirmation and removes its card', async () => {
    start();
    await loadWith([WEEKLY, ONCE]);
    el()
      .querySelector<HTMLButtonElement>('button[aria-label="maintenance.list.deleteNamed"]')
      ?.click();
    await settle();

    http.expectOne({ method: 'DELETE', url: '/api/v1/maintenance/mw-weekly' }).flush(null);
    await settle();

    expect(dialogOpen).toHaveBeenCalled();
    expect(text()).not.toContain('Backups');
    expect(text()).toContain('Database patch');
  });

  it('keeps the window when the deletion is not confirmed', async () => {
    start();
    await loadWith([WEEKLY]);
    answer = false;
    el()
      .querySelector<HTMLButtonElement>('button[aria-label="maintenance.list.deleteNamed"]')
      ?.click();
    await settle();

    http.expectNone((r) => r.method === 'DELETE');
    expect(text()).toContain('Backups');
  });

  it('shows the action error when the deletion fails', async () => {
    start();
    await loadWith([WEEKLY]);
    el()
      .querySelector<HTMLButtonElement>('button[aria-label="maintenance.list.deleteNamed"]')
      ?.click();
    await settle();
    http
      .expectOne({ method: 'DELETE', url: '/api/v1/maintenance/mw-weekly' })
      .flush({}, { status: 500, statusText: 'Internal Server Error' });
    await settle();

    expect(el().querySelector('[role="alert"]')?.textContent).toContain(
      'maintenance.errors.action',
    );
    expect(text()).toContain('Backups');
  });

  it('offers edit and delete to editors only', async () => {
    start();
    await loadWith([WEEKLY]);
    expect(el().querySelector('a[aria-label="maintenance.list.editNamed"]')).not.toBeNull();
    expect(el().querySelector('button[aria-label="maintenance.list.deleteNamed"]')).not.toBeNull();

    canEdit.set(false);
    fixture.detectChanges();
    expect(el().querySelector('a[aria-label="maintenance.list.editNamed"]')).toBeNull();
    expect(el().querySelector('button[aria-label="maintenance.list.deleteNamed"]')).toBeNull();
  });
});
