// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { signal } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { MatDialog } from '@angular/material/dialog';
import { MatSnackBar } from '@angular/material/snack-bar';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { of } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Me, User } from '../../api/gen/model';
import { AuthService } from '../../core/auth/auth.service';
import { UsersPage } from './users-page';

const ME: Me = {
  id: 'me',
  username: 'admin',
  tenantId: 't1',
  roles: ['tenant-admin'],
  authMode: 'local',
};

const USERS: User[] = [
  {
    id: 'me',
    username: 'admin',
    role: 'tenant-admin',
    disabled: false,
    createdAt: '2026-01-01T00:00:00Z',
  },
  {
    id: 'p1',
    username: 'root',
    role: 'platform-admin',
    disabled: false,
    createdAt: '2026-01-02T00:00:00Z',
  },
  {
    id: 'bob',
    username: 'bob',
    displayName: 'Bob',
    role: 'tenant-viewer',
    disabled: true,
    createdAt: '2026-01-03T00:00:00Z',
  },
];

describe('UsersPage', () => {
  let fixture: ComponentFixture<UsersPage>;
  let http: HttpTestingController;
  /** Answer of the next dialog: the user dialog's result or the confirmation. */
  let answer: boolean;
  let dialogOpen: ReturnType<typeof vi.fn>;
  let snackOpen: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    answer = true;
    dialogOpen = vi.fn(() => ({ afterClosed: () => of(answer) }));
    snackOpen = vi.fn();
    TestBed.configureTestingModule({
      imports: [
        UsersPage,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        { provide: AuthService, useValue: { me: signal(ME).asReadonly() } },
        { provide: MatDialog, useValue: { open: dialogOpen } },
        { provide: MatSnackBar, useValue: { open: snackOpen } },
      ],
    });
    fixture = TestBed.createComponent(UsersPage);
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

  async function loadWith(users: User[]) {
    fixture.detectChanges();
    http.expectOne({ method: 'GET', url: '/api/v1/users' }).flush(users);
    await fixture.whenStable();
    fixture.detectChanges();
  }

  it('lists the users sorted by name', async () => {
    await loadWith(USERS);

    const names = [...root().querySelectorAll('.row__name')].map((el) => el.textContent?.trim());
    expect(names).toEqual(['admin', 'Bob', 'root']);
  });

  it('disables the actions the server would refuse', async () => {
    await loadWith(USERS);

    expect(button('common.edit: root')?.disabled).toBe(true);
    expect(button('common.delete: root')?.disabled).toBe(true);
    expect(button('common.delete: admin')?.disabled).toBe(true);
    expect(button('common.edit: admin')?.disabled).toBe(false);
    expect(button('common.edit: bob')?.disabled).toBe(false);
    expect(button('common.delete: bob')?.disabled).toBe(false);
  });

  it('shows a translated error when the list cannot be loaded', async () => {
    fixture.detectChanges();
    http
      .expectOne({ method: 'GET', url: '/api/v1/users' })
      .flush(
        { title: 'Forbidden', status: 403, detail: 'nope' },
        { status: 403, statusText: 'Forbidden' },
      );
    await fixture.whenStable();
    fixture.detectChanges();

    expect(root().querySelector('[role="alert"]')?.textContent).toContain('users.error.forbidden');
  });

  it('shows the loading text while the list is requested', () => {
    fixture.detectChanges();

    expect(root().textContent).toContain('common.loading');
    http.expectOne({ method: 'GET', url: '/api/v1/users' }).flush([]);
  });

  it('shows the empty text when there are no users', async () => {
    await loadWith([]);

    expect(root().textContent).toContain('common.empty');
  });

  it('marks the signed-in user, shows roles and the disabled state', async () => {
    await loadWith(USERS);

    expect(root().querySelector('.you')?.textContent).toContain('users.you');
    expect(root().textContent).toContain('users.roles.tenant-viewer');
    expect(root().textContent).toContain('users.disabled');
  });

  it('retries loading the list after an error', async () => {
    fixture.detectChanges();
    http
      .expectOne({ method: 'GET', url: '/api/v1/users' })
      .flush({}, { status: 500, statusText: 'Internal Server Error' });
    await fixture.whenStable();
    fixture.detectChanges();

    const retry = [...root().querySelectorAll('button')].find((b) =>
      b.textContent.includes('common.retry'),
    );
    retry?.click();
    await loadWith(USERS);

    expect(root().querySelectorAll('.row__name').length).toBe(3);
  });

  it('opens the create dialog and reloads the list when a user was saved', async () => {
    await loadWith(USERS);
    root().querySelector<HTMLButtonElement>('app-page-header button')?.click();
    await fixture.whenStable();

    expect(dialogOpen.mock.calls[0]?.[1]).toMatchObject({ data: { mode: 'create' } });
    http.expectOne({ method: 'GET', url: '/api/v1/users' }).flush(USERS);
    await fixture.whenStable();
    expect(snackOpen).toHaveBeenCalledWith('users.saved.created', undefined, { duration: 4000 });
  });

  it('does not reload the list when the create dialog was closed without saving', async () => {
    await loadWith(USERS);
    answer = false;
    root().querySelector<HTMLButtonElement>('app-page-header button')?.click();
    await fixture.whenStable();

    expect(snackOpen).not.toHaveBeenCalled();
    http.expectNone({ method: 'GET', url: '/api/v1/users' });
  });

  it('opens the edit dialog for a row with its rights and reloads after a change', async () => {
    await loadWith(USERS);
    answer = true;
    button('common.edit: bob')?.click();
    await fixture.whenStable();

    expect(dialogOpen.mock.calls[0]?.[1]).toMatchObject({
      data: { mode: 'edit', user: { id: 'bob' } },
    });
    http.expectOne({ method: 'GET', url: '/api/v1/users' }).flush(USERS);
    await fixture.whenStable();
    expect(snackOpen).toHaveBeenCalledWith('users.saved.updated', undefined, { duration: 4000 });
  });

  it('deletes a user after confirmation and reloads the list', async () => {
    await loadWith(USERS);
    answer = true;
    button('common.delete: bob')?.click();
    await fixture.whenStable();

    http.expectOne({ method: 'DELETE', url: '/api/v1/users/bob' }).flush(null);
    await fixture.whenStable();
    http.expectOne({ method: 'GET', url: '/api/v1/users' }).flush(USERS);
    await fixture.whenStable();

    expect(snackOpen).toHaveBeenCalledWith('users.saved.deleted', undefined, { duration: 4000 });
  });

  it('keeps the user when the deletion is not confirmed', async () => {
    await loadWith(USERS);
    answer = false;
    button('common.delete: bob')?.click();
    await fixture.whenStable();

    http.expectNone({ method: 'DELETE', url: '/api/v1/users/bob' });
  });

  it('shows the translated error of a failed deletion', async () => {
    await loadWith(USERS);
    answer = true;
    button('common.delete: bob')?.click();
    await fixture.whenStable();
    http
      .expectOne({ method: 'DELETE', url: '/api/v1/users/bob' })
      .flush({}, { status: 409, statusText: 'Conflict' });
    await fixture.whenStable();

    expect(snackOpen).toHaveBeenCalledWith('users.error.conflict', undefined, { duration: 4000 });
  });
});
