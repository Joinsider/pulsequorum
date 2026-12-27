// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { FormGroup } from '@angular/forms';
import { MAT_DIALOG_DATA, MatDialog, MatDialogRef } from '@angular/material/dialog';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { of } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Plan } from '../../api/gen/model';
import { PlanDialog, PlanDialogData, openPlanDialog } from './plan-dialog';

const PRO: Plan = {
  id: 'pro',
  name: 'Pro',
  limits: {
    maxMonitors: 100,
    minIntervalSeconds: 30,
    maxChannels: null,
    maxStatusPages: 2,
    maxPrivateProbes: 0,
  },
} as Plan;

describe('PlanDialog', () => {
  let fixture: ComponentFixture<PlanDialog>;
  let http: HttpTestingController;
  let close: ReturnType<typeof vi.fn>;

  function open(data: PlanDialogData): void {
    TestBed.configureTestingModule({
      imports: [
        PlanDialog,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        { provide: MAT_DIALOG_DATA, useValue: data },
        { provide: MatDialogRef, useValue: { close } },
      ],
    });
    http = TestBed.inject(HttpTestingController);
    fixture = TestBed.createComponent(PlanDialog);
    fixture.detectChanges();
  }

  function el(): HTMLElement {
    return fixture.nativeElement as HTMLElement;
  }

  function text(): string {
    return el().textContent ?? '';
  }

  function form(): FormGroup {
    return (fixture.componentInstance as unknown as { form: FormGroup }).form;
  }

  function limitsGroup(): FormGroup {
    return form().get('limits') as FormGroup;
  }

  function submit(): void {
    el().querySelector<HTMLButtonElement>('button[type="submit"]')?.click();
    fixture.detectChanges();
  }

  beforeEach(() => {
    close = vi.fn();
  });

  afterEach(() => {
    TestBed.resetTestingModule();
    http.verify();
  });

  describe('create', () => {
    beforeEach(() => {
      open({ mode: 'create', takenIds: ['default', 'pro'] });
    });

    it('shows the create title and an editable identifier', () => {
      expect(text()).toContain('admin.plans.dialog.createTitle');
      expect(form().controls['id'].enabled).toBe(true);
    });

    it('explains an empty identifier and an empty name when submitted', () => {
      submit();

      expect(text()).toContain('admin.plans.dialog.errors.required');
      expect(text()).toContain('admin.plans.dialog.errors.name');
      http.expectNone((r) => r.method === 'PUT');
    });

    it.each([
      ['Bad ID', 'admin.plans.dialog.errors.pattern'],
      ['system', 'admin.plans.dialog.errors.reserved'],
      ['pro', 'admin.plans.dialog.errors.taken'],
    ])('explains why the identifier %s is refused', (id, key) => {
      form().controls['id'].setValue(id);
      form().controls['id'].markAsTouched();
      fixture.detectChanges();

      expect(text()).toContain(key);
    });

    it('explains a name that is too long', () => {
      form().controls['name'].setValue('x'.repeat(101));
      form().controls['name'].markAsTouched();
      fixture.detectChanges();

      expect(text()).toContain('admin.plans.dialog.errors.nameLength');
    });

    it('explains a limit that is not a whole number or is out of range', () => {
      limitsGroup().controls['maxMonitors'].setValue('1.5');
      limitsGroup().controls['minIntervalSeconds'].setValue('0');
      limitsGroup().markAllAsTouched();
      fixture.detectChanges();

      expect(text()).toContain('admin.limits.rule');
      expect(text().match(/admin\.limits\.rule/g)?.length).toBe(2);
    });

    it('creates the plan with its trimmed name, unlimited empty limits and closes with true', async () => {
      form().controls['id'].setValue(' gold ');
      form().controls['name'].setValue('  Gold  ');
      limitsGroup().controls['maxChannels'].setValue('10');
      submit();

      const req = http.expectOne({ method: 'PUT', url: '/api/v1/admin/plans/gold' });
      expect(req.request.body).toEqual({
        name: 'Gold',
        limits: {
          maxMonitors: null,
          minIntervalSeconds: null,
          maxChannels: 10,
          maxStatusPages: null,
          maxPrivateProbes: null,
        },
      });
      req.flush({}, { status: 200, statusText: 'OK' });
      await fixture.whenStable();

      expect(close).toHaveBeenCalledWith(true);
    });

    it('shows the conflict text and the server detail, and keeps the dialog open', async () => {
      form().controls['id'].setValue('gold');
      form().controls['name'].setValue('Gold');
      submit();
      http
        .expectOne({ method: 'PUT', url: '/api/v1/admin/plans/gold' })
        .flush(
          { type: 'about:blank', title: 'Conflict', status: 409, detail: 'plan changed meanwhile' },
          { status: 409, statusText: 'Conflict' },
        );
      await fixture.whenStable();
      fixture.detectChanges();

      expect(el().querySelector('[role="alert"]')?.textContent).toContain('admin.failure.conflict');
      expect(el().querySelector('[role="alert"] .detail')?.textContent).toContain(
        'plan changed meanwhile',
      );
      expect(close).not.toHaveBeenCalled();
    });

    it('shows the server text of a field error on the name', async () => {
      form().controls['id'].setValue('gold');
      form().controls['name'].setValue('Gold');
      submit();
      http.expectOne({ method: 'PUT', url: '/api/v1/admin/plans/gold' }).flush(
        {
          type: 'about:blank',
          title: 'Validation Failed',
          status: 422,
          errors: [{ field: '/name', message: 'name is reserved by the system' }],
        },
        { status: 422, statusText: 'Unprocessable Entity' },
      );
      await fixture.whenStable();
      fixture.detectChanges();

      expect(text()).toContain('name is reserved by the system');
    });

    it('closes with false when cancelled', () => {
      el().querySelector<HTMLButtonElement>('button[mat-dialog-close], button')?.click();
      expect(close).toHaveBeenCalledWith(false);
    });
  });

  describe('edit', () => {
    it('shows the plan identifier read-only and keeps the name and limits', () => {
      open({ mode: 'edit', takenIds: [], plan: PRO });

      expect(text()).toContain('admin.plans.dialog.editTitle');
      expect(el().querySelector('code')?.textContent).toContain('pro');
      expect(form().controls['id'].disabled).toBe(true);
      expect(form().controls['name'].value).toBe('Pro');
      expect(limitsGroup().controls['maxMonitors'].value).toBe('100');
    });

    it('saves a changed plan with a PUT on its identifier', async () => {
      open({ mode: 'edit', takenIds: [], plan: PRO });
      limitsGroup().controls['maxStatusPages'].setValue('5');
      submit();

      const req = http.expectOne({ method: 'PUT', url: '/api/v1/admin/plans/pro' });
      expect(req.request.body.limits.maxStatusPages).toBe(5);
      req.flush({}, { status: 200, statusText: 'OK' });
      await fixture.whenStable();

      expect(close).toHaveBeenCalledWith(true);
    });

    it('closes with false without a request when nothing changed', async () => {
      open({ mode: 'edit', takenIds: [], plan: PRO });
      submit();
      await fixture.whenStable();

      expect(close).toHaveBeenCalledWith(false);
      http.expectNone((r) => r.method === 'PUT');
    });

    it('does not submit a second time while the request runs', async () => {
      open({ mode: 'edit', takenIds: [], plan: PRO });
      form().controls['name'].setValue('Pro plus');
      submit();
      submit();
      fixture.detectChanges();
      expect(el().querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(true);
      http.expectOne({ method: 'PUT', url: '/api/v1/admin/plans/pro' }).flush({});
      await fixture.whenStable();
    });
  });
});

describe('openPlanDialog', () => {
  it('resolves to true when the server saved a change', async () => {
    const open = vi.fn((_dialog: unknown, _config?: unknown) => ({ afterClosed: () => of(true) }));
    await expect(
      openPlanDialog({ open } as unknown as MatDialog, { mode: 'create', takenIds: [] }),
    ).resolves.toBe(true);
  });

  it('resolves to false when the dialog closed without a change', async () => {
    const open = vi.fn((_dialog: unknown, _config?: unknown) => ({ afterClosed: () => of(false) }));
    await expect(
      openPlanDialog({ open } as unknown as MatDialog, { mode: 'edit', takenIds: [], plan: PRO }),
    ).resolves.toBe(false);
  });
});
