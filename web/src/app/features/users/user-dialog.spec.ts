// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { FormGroup } from '@angular/forms';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { MAT_DIALOG_DATA, MatDialogRef } from '@angular/material/dialog';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Role, User } from '../../api/gen/model';
import { UserDialog, UserDialogData } from './user-dialog';
import { userRights } from './user-rules';

const BOB: User = {
  id: 'bob',
  username: 'bob',
  displayName: 'Bob',
  role: 'tenant-viewer',
  disabled: false,
  createdAt: '2026-01-03T00:00:00Z',
};

const FULL_RIGHTS = {
  editable: true,
  canChangeRole: true,
  canDisable: true,
  canDelete: true,
  canResetPassword: true,
  lockKey: null,
};

const ASSIGNABLE: Role[] = ['tenant-admin', 'tenant-editor', 'tenant-viewer'];

describe('UserDialog', () => {
  let fixture: ComponentFixture<UserDialog>;
  let http: HttpTestingController;
  let close: ReturnType<typeof vi.fn>;

  function open(data: UserDialogData): void {
    TestBed.configureTestingModule({
      imports: [
        UserDialog,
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
    fixture = TestBed.createComponent(UserDialog);
    fixture.detectChanges();
  }

  function el(): HTMLElement {
    return fixture.nativeElement as HTMLElement;
  }

  function text(): string {
    return el().textContent ?? '';
  }

  function button(label: string): HTMLButtonElement | undefined {
    return [...el().querySelectorAll('button')].find((b) => b.textContent.includes(label));
  }

  function form(): FormGroup {
    return (fixture.componentInstance as unknown as { form: FormGroup }).form;
  }

  function fillNewUser(): void {
    const f = form();
    f.controls['username'].setValue('alice');
    f.controls['password'].setValue('correct horse battery');
    f.controls['passwordRepeat'].setValue('correct horse battery');
  }

  beforeEach(() => {
    close = vi.fn();
  });

  afterEach(() => {
    TestBed.resetTestingModule();
    http.verify();
  });

  describe('create mode', () => {
    beforeEach(() => {
      open({ mode: 'create', assignable: ASSIGNABLE });
    });

    it('shows the create title and the password fields', () => {
      expect(text()).toContain('users.createTitle');
      expect(text()).toContain('users.password');
      expect(text()).toContain('users.passwordRepeat');
    });

    it('shows the required texts and sends nothing when submitted empty', () => {
      button('users.submitCreate')?.click();
      fixture.detectChanges();

      expect(text()).toContain('users.error.required');
      expect(close).not.toHaveBeenCalled();
      http.expectNone((r) => r.method === 'POST');
    });

    it('explains the username rule for a name that is too short', () => {
      form().controls['username'].setValue('ab');
      form().controls['username'].markAsTouched();
      fixture.detectChanges();

      expect(text()).toContain('users.usernameRule');
    });

    it('explains the password rule for a short password', () => {
      form().controls['password'].setValue('short');
      form().controls['password'].markAsTouched();
      fixture.detectChanges();

      expect(text()).toContain('users.passwordRule');
    });

    it('explains the length limit of a very long password', () => {
      form().controls['password'].setValue('x'.repeat(300));
      form().controls['password'].markAsTouched();
      fixture.detectChanges();

      expect(text()).toContain('users.passwordTooLong');
    });

    it('shows the mismatch text once the repeated password was left', () => {
      form().controls['password'].setValue('correct horse battery');
      form().controls['passwordRepeat'].setValue('something else entirely');
      form().controls['passwordRepeat'].markAsTouched();
      fixture.detectChanges();

      expect(text()).toContain('users.passwordMismatch');
    });

    it('creates the user with the trimmed display name and closes with true', async () => {
      fillNewUser();
      form().controls['displayName'].setValue('  Alice A.  ');
      button('users.submitCreate')?.click();
      await fixture.whenStable();

      const req = http.expectOne({ method: 'POST', url: '/api/v1/users' });
      expect(req.request.body).toEqual({
        username: 'alice',
        displayName: 'Alice A.',
        password: 'correct horse battery',
        role: 'tenant-viewer',
      });
      req.flush({}, { status: 201, statusText: 'Created' });
      await fixture.whenStable();

      expect(close).toHaveBeenCalledWith(true);
    });

    it('leaves out a blank display name', async () => {
      fillNewUser();
      form().controls['displayName'].setValue('   ');
      button('users.submitCreate')?.click();
      await fixture.whenStable();

      const req = http.expectOne({ method: 'POST', url: '/api/v1/users' });
      expect(req.request.body.displayName).toBeUndefined();
      req.flush({}, { status: 201, statusText: 'Created' });
    });

    it('shows the conflict text and keeps the dialog open on 409', async () => {
      fillNewUser();
      button('users.submitCreate')?.click();
      await fixture.whenStable();
      http
        .expectOne({ method: 'POST', url: '/api/v1/users' })
        .flush({ title: 'Conflict', status: 409 }, { status: 409, statusText: 'Conflict' });
      await fixture.whenStable();
      fixture.detectChanges();

      expect(el().querySelector('[role="alert"]')?.textContent).toContain('users.error.conflict');
      expect(close).not.toHaveBeenCalled();
    });

    it('shows the server text of a field error on the username', async () => {
      fillNewUser();
      button('users.submitCreate')?.click();
      await fixture.whenStable();
      http.expectOne({ method: 'POST', url: '/api/v1/users' }).flush(
        {
          type: 'about:blank',
          title: 'Validation Failed',
          status: 422,
          errors: [{ field: '/username', message: 'name already taken elsewhere' }],
        },
        { status: 422, statusText: 'Unprocessable Entity' },
      );
      await fixture.whenStable();
      fixture.detectChanges();

      expect(text()).toContain('name already taken elsewhere');
    });

    it('disables the submit button while the request runs', async () => {
      fillNewUser();
      button('users.submitCreate')?.click();
      fixture.detectChanges();
      expect(button('users.submitCreate')?.disabled).toBe(true);
      http
        .expectOne({ method: 'POST', url: '/api/v1/users' })
        .flush({}, { status: 201, statusText: 'Created' });
    });

    it('closes with false when cancelled', () => {
      button('common.cancel')?.click();
      expect(close).toHaveBeenCalledWith(false);
    });
  });

  describe('edit mode', () => {
    it('shows the read-only username and the current values', () => {
      open({ mode: 'edit', assignable: ASSIGNABLE, user: BOB, rights: FULL_RIGHTS });

      expect(text()).toContain('users.editTitle');
      expect(el().querySelector('.readonly')?.textContent).toContain('bob');
      expect(form().controls['displayName'].value).toBe('Bob');
      expect(form().controls['role'].value).toBe('tenant-viewer');
      expect(text()).toContain('users.newPasswordOptional');
    });

    it('keeps the current role selectable when it is no longer assignable', () => {
      open({
        mode: 'edit',
        assignable: ASSIGNABLE,
        user: { ...BOB, role: 'platform-admin' },
        rights: FULL_RIGHTS,
      });

      const component = fixture.componentInstance as unknown as { roleOptions: Role[] };
      expect(component.roleOptions).toContain('platform-admin');
    });

    it('sends only the changed fields as a PATCH and closes with true', async () => {
      open({ mode: 'edit', assignable: ASSIGNABLE, user: BOB, rights: FULL_RIGHTS });
      form().controls['displayName'].setValue('Robert');
      form().controls['role'].setValue('tenant-editor');
      button('common.save')?.click();
      await fixture.whenStable();

      const req = http.expectOne({ method: 'PUT', url: '/api/v1/users/bob' });
      expect(req.request.body).toEqual({ displayName: 'Robert', role: 'tenant-editor' });
      req.flush({}, { status: 200, statusText: 'OK' });
      await fixture.whenStable();

      expect(close).toHaveBeenCalledWith(true);
    });

    it('closes with false without a request when nothing changed', async () => {
      open({ mode: 'edit', assignable: ASSIGNABLE, user: BOB, rights: FULL_RIGHTS });
      button('common.save')?.click();
      await fixture.whenStable();

      expect(close).toHaveBeenCalledWith(false);
      http.expectNone((r) => r.method === 'PATCH');
    });

    it('explains the lock and leaves out the role for a user who cannot change it', () => {
      const user = { ...BOB, id: 'me', username: 'me' };
      const rights = userRights(
        user,
        { id: 'me', username: 'me', tenantId: 't', roles: ['tenant-admin'], authMode: 'local' },
        [user],
      );
      open({ mode: 'edit', assignable: ASSIGNABLE, user, rights });

      expect(text()).toContain('users.lock.self');
      expect(form().controls['role'].disabled).toBe(true);
      expect(form().controls['disabled'].disabled).toBe(true);
      expect(text()).not.toContain('users.newPasswordOptional');
    });

    it('does not show the password fields without the right to reset them', () => {
      open({
        mode: 'edit',
        assignable: ASSIGNABLE,
        user: BOB,
        rights: { ...FULL_RIGHTS, canResetPassword: false },
      });

      expect(form().controls['password'].disabled).toBe(true);
      expect(text()).not.toContain('users.newPasswordOptional');
    });

    it('sends a new password when one is typed and the repeat matches', async () => {
      open({ mode: 'edit', assignable: ASSIGNABLE, user: BOB, rights: FULL_RIGHTS });
      form().controls['password'].setValue('a brand new password');
      form().controls['passwordRepeat'].setValue('a brand new password');
      button('common.save')?.click();
      await fixture.whenStable();

      const req = http.expectOne({ method: 'PUT', url: '/api/v1/users/bob' });
      expect(req.request.body).toEqual({ password: 'a brand new password' });
      req.flush({}, { status: 200, statusText: 'OK' });
    });

    it('shows the forbidden text when the server refuses the change', async () => {
      open({ mode: 'edit', assignable: ASSIGNABLE, user: BOB, rights: FULL_RIGHTS });
      form().controls['displayName'].setValue('Robert');
      button('common.save')?.click();
      await fixture.whenStable();
      http
        .expectOne({ method: 'PUT', url: '/api/v1/users/bob' })
        .flush({ title: 'Forbidden', status: 403 }, { status: 403, statusText: 'Forbidden' });
      await fixture.whenStable();
      fixture.detectChanges();

      expect(el().querySelector('[role="alert"]')?.textContent).toContain('users.error.forbidden');
    });

    it('shows the unexpected text for an error that is not an HTTP error', async () => {
      open({ mode: 'edit', assignable: ASSIGNABLE, user: BOB, rights: FULL_RIGHTS });
      form().controls['displayName'].setValue('Robert');
      button('common.save')?.click();
      await fixture.whenStable();
      http
        .expectOne({ method: 'PUT', url: '/api/v1/users/bob' })
        .error(new ProgressEvent('error'), { status: 0 });
      await fixture.whenStable();
      fixture.detectChanges();

      expect(el().querySelector('[role="alert"]')?.textContent).toContain('users.error.offline');
    });

    it('disables the save button while the request is pending', async () => {
      open({ mode: 'edit', assignable: ASSIGNABLE, user: BOB, rights: FULL_RIGHTS });
      form().controls['displayName'].setValue('Robert');
      button('common.save')?.click();
      fixture.detectChanges();

      expect(button('common.save')?.disabled).toBe(true);
      http.expectOne({ method: 'PUT', url: '/api/v1/users/bob' }).flush({});
    });

    it('does not submit twice while a request is running', async () => {
      open({ mode: 'edit', assignable: ASSIGNABLE, user: BOB, rights: FULL_RIGHTS });
      form().controls['displayName'].setValue('Robert');
      const component = fixture.componentInstance as unknown as { submit: () => Promise<void> };
      const first = component.submit();
      const second = component.submit();
      await Promise.resolve();
      http.expectOne({ method: 'PUT', url: '/api/v1/users/bob' }).flush({});
      await Promise.all([first, second]);

      expect(close).toHaveBeenCalledTimes(1);
    });
  });
});
