// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { MatDialog } from '@angular/material/dialog';
import { MatSnackBar } from '@angular/material/snack-bar';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { of } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Plan, Tenant } from '../../api/gen/model';
import { TenantsPage } from './tenants-page';

const PLANS: Plan[] = [
  {
    id: 'default',
    name: 'Default',
    limits: {},
    tenantCount: 1,
    createdAt: '2026-10-01T00:00:00Z',
    updatedAt: '2026-10-01T00:00:00Z',
  },
  {
    id: 'starter',
    name: 'Starter',
    limits: { maxMonitors: 10 },
    tenantCount: 1,
    createdAt: '2026-10-01T00:00:00Z',
    updatedAt: '2026-10-01T00:00:00Z',
  },
];

function tenant(overrides: Partial<Tenant>): Tenant {
  return {
    id: 'acme',
    name: 'Acme',
    plan: 'starter',
    limits: {},
    effectiveLimits: { maxMonitors: 10 },
    suspended: false,
    source: 'admin',
    usage: { monitors: 3, channels: 0 },
    exceeded: [],
    createdAt: '2026-10-01T00:00:00Z',
    updatedAt: '2026-10-01T00:00:00Z',
    ...overrides,
  };
}

const TENANTS: Tenant[] = [
  tenant({
    id: 'default',
    name: 'Default',
    plan: 'default',
    effectiveLimits: {},
    source: 'bootstrap',
  }),
  tenant({
    id: 'globex',
    name: 'Globex',
    usage: { monitors: 12, channels: 0, minIntervalSeconds: 30 },
    effectiveLimits: { maxMonitors: 10, minIntervalSeconds: 60 },
    exceeded: [{ limit: 'maxMonitors', allowed: 10, actual: 12 }],
  }),
  tenant({ id: 'idle', name: 'Idle', suspended: true }),
];

describe('TenantsPage', () => {
  let fixture: ComponentFixture<TenantsPage>;
  let http: HttpTestingController;
  /** Answer of every dialog (tenant form, confirmation, delete dialog). */
  let answer: boolean;
  let dialogOpen: ReturnType<typeof vi.fn>;
  let snackOpen: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    answer = true;
    dialogOpen = vi.fn((_dialog: unknown, _config?: unknown) => ({
      afterClosed: () => of(answer),
    }));
    snackOpen = vi.fn();
    TestBed.configureTestingModule({
      imports: [
        TenantsPage,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        { provide: MatDialog, useValue: { open: dialogOpen } },
        { provide: MatSnackBar, useValue: { open: snackOpen } },
      ],
    });
    fixture = TestBed.createComponent(TenantsPage);
    http = TestBed.inject(HttpTestingController);
  });

  afterEach(() => {
    TestBed.resetTestingModule();
    http.verify();
  });

  function root(): HTMLElement {
    return fixture.nativeElement as HTMLElement;
  }

  function button(label: string): HTMLButtonElement | null {
    return root().querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
  }

  async function loadWith(tenants: Tenant[]): Promise<void> {
    fixture.detectChanges();
    http.expectOne({ method: 'GET', url: '/api/v1/admin/tenants' }).flush(tenants);
    http.expectOne({ method: 'GET', url: '/api/v1/admin/plans' }).flush(PLANS);
    await fixture.whenStable();
    fixture.detectChanges();
  }

  it('lists the tenants and highlights the ones over a limit', async () => {
    await loadWith(TENANTS);

    const rows = [...root().querySelectorAll<HTMLElement>('[data-testid="tenant-row"]')];
    expect(rows).toHaveLength(3);
    expect(rows.map((r) => r.classList.contains('row--exceeded'))).toEqual([false, true, false]);
    expect(root().querySelector('.exceeded')?.textContent).toContain(
      'admin.tenants.exceeded.maxMonitors',
    );
  });

  it('shows the plan name instead of the plan ID when the plan is known', async () => {
    await loadWith(TENANTS);

    expect(root().textContent).toContain('admin.tenants.planLabel: Starter');
  });

  it('offers no suspend, resume or delete for the default tenant', async () => {
    await loadWith(TENANTS);

    expect(button('admin.tenants.suspend: Default')).toBeNull();
    expect(button('admin.tenants.resume: Default')).toBeNull();
    expect(button('common.delete: Default')).toBeNull();
    expect(button('common.edit: Default')).not.toBeNull();
  });

  it('enables delete only for a suspended tenant', async () => {
    await loadWith(TENANTS);

    expect(button('common.delete: Globex')?.disabled).toBe(true);
    expect(button('common.delete: Idle')?.disabled).toBe(false);
    expect(button('admin.tenants.resume: Idle')).not.toBeNull();
    expect(button('admin.tenants.suspend: Globex')).not.toBeNull();
  });

  it('shows a translated error with the server detail when the list cannot be loaded', async () => {
    fixture.detectChanges();
    http.expectOne({ method: 'GET', url: '/api/v1/admin/plans' }).flush([]);
    http
      .expectOne({ method: 'GET', url: '/api/v1/admin/tenants' })
      .flush({ title: 'Forbidden', status: 403 }, { status: 403, statusText: 'Forbidden' });
    await fixture.whenStable();
    fixture.detectChanges();

    expect(root().querySelector('[role="alert"]')?.textContent).toContain(
      'admin.failure.forbidden',
    );
  });

  /** Answers the reload that follows a change. */
  async function reload(tenants: Tenant[]): Promise<void> {
    await fixture.whenStable();
    http.expectOne({ method: 'GET', url: '/api/v1/admin/tenants' }).flush(tenants);
    http.expectOne({ method: 'GET', url: '/api/v1/admin/plans' }).flush(PLANS);
    await fixture.whenStable();
    fixture.detectChanges();
  }

  it('shows the loading text until the tenants and plans arrive', () => {
    fixture.detectChanges();

    expect(root().textContent).toContain('common.loading');
    http.expectOne({ method: 'GET', url: '/api/v1/admin/tenants' }).flush([]);
    http.expectOne({ method: 'GET', url: '/api/v1/admin/plans' }).flush([]);
  });

  it('shows the empty text without tenants', async () => {
    await loadWith([]);

    expect(root().textContent).toContain('admin.tenants.empty');
  });

  it('shows the plan ID when the plan of a tenant is unknown, and the organisation', async () => {
    await loadWith([tenant({ id: 'x', name: 'Xeno', plan: 'gone', orgId: 'org-7' })]);

    expect(root().textContent).toContain('admin.tenants.planLabel: gone');
    expect(root().textContent).toContain('org-7');
  });

  it('retries loading after a failed load', async () => {
    fixture.detectChanges();
    http.expectOne({ method: 'GET', url: '/api/v1/admin/tenants' }).flush([]);
    http
      .expectOne({ method: 'GET', url: '/api/v1/admin/plans' })
      .flush({}, { status: 500, statusText: 'Internal Server Error' });
    await fixture.whenStable();
    fixture.detectChanges();

    const retry = [...root().querySelectorAll('button')].find((b) =>
      b.textContent.includes('common.retry'),
    );
    retry?.click();
    await loadWith(TENANTS);

    expect(root().querySelectorAll('[data-testid="tenant-row"]')).toHaveLength(3);
  });

  it('creates a tenant through the dialog and reloads the list', async () => {
    await loadWith(TENANTS);
    root().querySelector<HTMLButtonElement>('app-page-header button')?.click();
    await reload(TENANTS);

    expect(dialogOpen.mock.calls[0]?.[1]).toMatchObject({ data: { mode: 'create' } });
    expect(snackOpen).toHaveBeenCalledWith('admin.tenants.created', undefined, { duration: 4000 });
  });

  it('edits a tenant through the dialog and reloads the list', async () => {
    await loadWith(TENANTS);
    button('common.edit: Globex')?.click();
    await reload(TENANTS);

    expect(dialogOpen.mock.calls[0]?.[1]).toMatchObject({
      data: { mode: 'edit', tenant: { id: 'globex' } },
    });
    expect(snackOpen).toHaveBeenCalledWith('admin.tenants.updated', undefined, { duration: 4000 });
  });

  it('does not reload after a declined create dialog', async () => {
    await loadWith(TENANTS);
    answer = false;
    root().querySelector<HTMLButtonElement>('app-page-header button')?.click();
    await fixture.whenStable();

    expect(snackOpen).not.toHaveBeenCalled();
    http.expectNone({ method: 'GET', url: '/api/v1/admin/tenants' });
  });

  it('suspends an active tenant after confirmation and reloads', async () => {
    await loadWith(TENANTS);
    button('admin.tenants.suspend: Globex')?.click();
    await fixture.whenStable();

    http.expectOne({ method: 'POST', url: '/api/v1/admin/tenants/globex/suspend' }).flush({});
    await reload(TENANTS);

    expect(snackOpen).toHaveBeenCalledWith('admin.tenants.suspended', undefined, {
      duration: 4000,
    });
  });

  it('sends nothing when the suspension is not confirmed', async () => {
    await loadWith(TENANTS);
    answer = false;
    button('admin.tenants.suspend: Globex')?.click();
    await fixture.whenStable();

    http.expectNone((r) => r.method === 'POST');
  });

  it('resumes a suspended tenant without a confirmation and reloads', async () => {
    await loadWith(TENANTS);
    button('admin.tenants.resume: Idle')?.click();
    await fixture.whenStable();

    expect(dialogOpen).not.toHaveBeenCalled();
    http.expectOne({ method: 'POST', url: '/api/v1/admin/tenants/idle/resume' }).flush({});
    await reload(TENANTS);

    expect(snackOpen).toHaveBeenCalledWith('admin.tenants.resumed', undefined, { duration: 4000 });
  });

  it('shows the action error with its detail and keeps the list', async () => {
    await loadWith(TENANTS);
    button('admin.tenants.suspend: Globex')?.click();
    await fixture.whenStable();
    http
      .expectOne({ method: 'POST', url: '/api/v1/admin/tenants/globex/suspend' })
      .flush(
        { type: 'about:blank', title: 'Conflict', status: 409, detail: 'tenant has jobs' },
        { status: 409, statusText: 'Conflict' },
      );
    await fixture.whenStable();
    fixture.detectChanges();

    expect(root().querySelector('[role="alert"]')?.textContent).toContain('admin.failure.conflict');
    expect(root().querySelector('[role="alert"] .detail')?.textContent).toContain(
      'tenant has jobs',
    );
    expect(root().querySelectorAll('[data-testid="tenant-row"]')).toHaveLength(3);
  });

  it('disables the actions of a tenant while its action is running', async () => {
    await loadWith(TENANTS);
    button('admin.tenants.suspend: Globex')?.click();
    await fixture.whenStable();
    fixture.detectChanges();

    expect(button('common.edit: Globex')?.disabled).toBe(true);
    expect(button('admin.tenants.suspend: Globex')?.disabled).toBe(true);
    http.expectOne({ method: 'POST', url: '/api/v1/admin/tenants/globex/suspend' }).flush({});
    await reload(TENANTS);
  });

  it('deletes a suspended tenant with its name as confirmation', async () => {
    await loadWith(TENANTS);
    button('common.delete: Idle')?.click();
    await fixture.whenStable();

    expect(dialogOpen.mock.calls[0]?.[1]).toMatchObject({ data: { name: 'Idle' } });
    const req = http.expectOne(
      (r) => r.method === 'DELETE' && r.url === '/api/v1/admin/tenants/idle',
    );
    expect(req.request.body).toEqual({ confirmName: 'Idle' });
    req.flush(null);
    await reload(TENANTS);

    expect(snackOpen).toHaveBeenCalledWith('admin.tenants.deleted', undefined, { duration: 4000 });
  });

  it('sends no delete when the delete dialog is cancelled', async () => {
    await loadWith(TENANTS);
    answer = false;
    button('common.delete: Idle')?.click();
    await fixture.whenStable();

    http.expectNone((r) => r.method === 'DELETE');
  });
});
