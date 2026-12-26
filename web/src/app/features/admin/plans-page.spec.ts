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
import { Plan } from '../../api/gen/model';
import { PlansPage } from './plans-page';

function plan(overrides: Partial<Plan>): Plan {
  return {
    id: 'starter',
    name: 'Starter',
    limits: { maxMonitors: 10 },
    tenantCount: 0,
    createdAt: '2026-10-01T00:00:00Z',
    updatedAt: '2026-10-01T00:00:00Z',
    ...overrides,
  };
}

describe('PlansPage', () => {
  let fixture: ComponentFixture<PlansPage>;
  let http: HttpTestingController;
  /** Answer of every dialog (plan form or confirmation). */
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
        PlansPage,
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
    fixture = TestBed.createComponent(PlansPage);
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

  async function loadWith(plans: Plan[]): Promise<void> {
    fixture.detectChanges();
    http.expectOne({ method: 'GET', url: '/api/v1/admin/plans' }).flush(plans);
    await fixture.whenStable();
    fixture.detectChanges();
  }

  it('lists the plans with their limits and tenant count', async () => {
    await loadWith([plan({ tenantCount: 2 })]);

    expect(root().querySelector('.row__name')?.textContent?.trim()).toBe('Starter');
    expect(root().querySelector('[data-limit="maxMonitors"]')?.textContent).toContain('10');
    expect(root().querySelector('[data-limit="maxChannels"]')?.textContent).toContain(
      'admin.limits.unlimited',
    );
    expect(root().querySelector('.count')?.textContent).toContain('admin.plans.tenantCount');
  });

  it('disables delete while tenants use the plan', async () => {
    await loadWith([plan({ tenantCount: 2 })]);

    expect(button('common.delete: Starter')?.disabled).toBe(true);
  });

  it('disables delete for the default plan even when unused', async () => {
    await loadWith([plan({ id: 'default', name: 'Default', tenantCount: 0 })]);

    expect(button('common.delete: Default')?.disabled).toBe(true);
  });

  it('enables delete for an unused plan other than default', async () => {
    await loadWith([plan({ tenantCount: 0 })]);

    expect(button('common.delete: Starter')?.disabled).toBe(false);
  });

  /** Answers the list reload that follows a change. */
  async function reload(plans: Plan[]): Promise<void> {
    await fixture.whenStable();
    http.expectOne({ method: 'GET', url: '/api/v1/admin/plans' }).flush(plans);
    await fixture.whenStable();
    fixture.detectChanges();
  }

  it('shows the loading text until the plans arrive', () => {
    fixture.detectChanges();

    expect(root().textContent).toContain('common.loading');
    http.expectOne({ method: 'GET', url: '/api/v1/admin/plans' }).flush([]);
  });

  it('shows the empty text without plans', async () => {
    await loadWith([]);

    expect(root().textContent).toContain('admin.plans.empty');
  });

  it('retries loading after a failed load', async () => {
    fixture.detectChanges();
    http
      .expectOne({ method: 'GET', url: '/api/v1/admin/plans' })
      .flush({}, { status: 500, statusText: 'Internal Server Error' });
    await fixture.whenStable();
    fixture.detectChanges();
    expect(root().querySelector('[role="alert"]')?.textContent).toContain('admin.failure.generic');

    [...root().querySelectorAll('button')]
      .find((b) => b.textContent.includes('common.retry'))
      ?.click();
    await loadWith([plan({})]);

    expect(root().querySelectorAll('.row__name')).toHaveLength(1);
  });

  it('creates a plan through the dialog with the IDs already taken', async () => {
    await loadWith([plan({ id: 'starter' })]);
    root().querySelector<HTMLButtonElement>('app-page-header button')?.click();
    await reload([plan({ id: 'starter' })]);

    expect(dialogOpen.mock.calls[0]?.[1]).toMatchObject({
      data: { mode: 'create', takenIds: ['starter'] },
    });
    expect(snackOpen).toHaveBeenCalledWith('admin.plans.created', undefined, { duration: 4000 });
  });

  it('edits a plan through the dialog and reloads the list', async () => {
    await loadWith([plan({})]);
    button('common.edit: Starter')?.click();
    await reload([plan({})]);

    expect(dialogOpen.mock.calls[0]?.[1]).toMatchObject({
      data: { mode: 'edit', plan: { id: 'starter' } },
    });
    expect(snackOpen).toHaveBeenCalledWith('admin.plans.updated', undefined, { duration: 4000 });
  });

  it('deletes an unused plan after confirmation and reloads', async () => {
    await loadWith([plan({ tenantCount: 0 })]);
    button('common.delete: Starter')?.click();
    await fixture.whenStable();

    http.expectOne({ method: 'DELETE', url: '/api/v1/admin/plans/starter' }).flush(null);
    await reload([]);

    expect(snackOpen).toHaveBeenCalledWith('admin.plans.deleted', undefined, { duration: 4000 });
  });

  it('sends no delete when the confirmation is declined', async () => {
    await loadWith([plan({ tenantCount: 0 })]);
    answer = false;
    button('common.delete: Starter')?.click();
    await fixture.whenStable();

    http.expectNone((r) => r.method === 'DELETE');
  });

  it('shows the refusal of a plan that is still in use, with the server detail', async () => {
    await loadWith([plan({ tenantCount: 0 })]);
    button('common.delete: Starter')?.click();
    await fixture.whenStable();
    http
      .expectOne({ method: 'DELETE', url: '/api/v1/admin/plans/starter' })
      .flush(
        { type: 'about:blank', title: 'Conflict', status: 409, detail: 'plan in use' },
        { status: 409, statusText: 'Conflict' },
      );
    await fixture.whenStable();
    fixture.detectChanges();

    expect(root().querySelector('[role="alert"]')?.textContent).toContain('admin.failure.conflict');
    expect(root().querySelector('[role="alert"] .detail')?.textContent).toContain('plan in use');
    expect(snackOpen).not.toHaveBeenCalled();
  });
});
