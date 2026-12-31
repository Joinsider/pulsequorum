// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { provideHttpClient, withInterceptors } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { Component } from '@angular/core';
import { MatDialog } from '@angular/material/dialog';
import { Router, provideRouter } from '@angular/router';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { authInterceptor } from './auth.interceptor';
import { Me } from '../../api/gen/model';
import { AuthService, displayNameFor, safeReturnUrl } from './auth.service';

@Component({ template: '' })
class Blank {}

const ME = {
  id: 'u1',
  username: 'alice',
  tenantId: 't1',
  roles: ['tenant-viewer'],
  authMode: 'local',
};

function token(name: string, inMs = 15 * 60_000) {
  return { accessToken: name, expiresAt: new Date(Date.now() + inMs).toISOString() };
}

describe('AuthService', () => {
  let auth: AuthService;
  let http: HttpTestingController;
  let router: Router;
  let dialog: { closeAll: ReturnType<typeof vi.fn> };

  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    dialog = { closeAll: vi.fn() };
    TestBed.configureTestingModule({
      providers: [
        provideRouter([{ path: 'login', component: Blank }]),
        provideHttpClient(withInterceptors([authInterceptor])),
        provideHttpClientTesting(),
        { provide: MatDialog, useValue: dialog },
      ],
    });
    auth = TestBed.inject(AuthService);
    http = TestBed.inject(HttpTestingController);
    router = TestBed.inject(Router);
  });

  afterEach(() => {
    http.verify();
    localStorage.clear();
    sessionStorage.clear();
  });

  async function flushMe() {
    await Promise.resolve();
    const me = http.expectOne('/api/v1/me');
    expect(me.request.headers.get('Authorization')).toMatch(/^Bearer /);
    me.flush(ME);
  }

  it('logs in, keeps the token in memory and loads the profile', async () => {
    const done = auth.login('alice', 'secret-secret');
    const req = http.expectOne('/api/v1/auth/login');
    expect(req.request.withCredentials).toBe(true);
    expect(req.request.headers.has('Authorization')).toBe(false);
    req.flush(token('a1'));
    await flushMe();
    await done;

    expect(auth.authenticated()).toBe(true);
    expect(auth.accessToken()).toBe('a1');
    expect(auth.me()?.username).toBe('alice');
    expect(auth.canEdit()).toBe(false);
  });

  it('sends the CSRF header and credentials on refresh', async () => {
    const done = auth.restore();
    const req = http.expectOne('/api/v1/auth/refresh');
    expect(req.request.headers.get('X-Requested-With')).toBe('pulsequorum');
    expect(req.request.withCredentials).toBe(true);
    req.flush(token('a1'));
    await flushMe();
    await done;
    expect(auth.status()).toBe('authenticated');
  });

  it('shares one refresh between concurrent callers (rotation must not be reused)', async () => {
    const a = auth.refresh();
    const b = auth.refresh();
    http.expectOne('/api/v1/auth/refresh').flush(token('a2'));
    await flushMe();
    expect(await a).toBe(true);
    expect(await b).toBe(true);
  });

  it('becomes anonymous when the refresh cookie is rejected', async () => {
    const done = auth.restore();
    http.expectOne('/api/v1/auth/refresh').flush({}, { status: 401, statusText: 'Unauthorized' });
    await done;
    expect(auth.status()).toBe('anonymous');
    expect(auth.accessToken()).toBeNull();
  });

  it('keeps a valid session when a refresh fails on the node (ADR 0036)', async () => {
    const login = auth.login('alice', 'secret-secret');
    http.expectOne('/api/v1/auth/login').flush(token('a1'));
    await flushMe();
    await login;

    const refreshed = auth.refresh();
    http.expectOne('/api/v1/auth/refresh').flush(null, { status: 0, statusText: 'Unknown Error' });
    expect(await refreshed).toBe(true);
    expect(auth.authenticated()).toBe(true);
    expect(auth.accessToken()).toBe('a1');
  });

  it('ends the session when a refresh fails on the node and the token is about to expire', async () => {
    const login = auth.login('alice', 'secret-secret');
    http.expectOne('/api/v1/auth/login').flush(token('a1', 3_000));
    await flushMe();
    await login;

    const refreshed = auth.refresh();
    http.expectOne('/api/v1/auth/refresh').flush(null, { status: 503, statusText: 'Unavailable' });
    expect(await refreshed).toBe(false);
    expect(auth.authenticated()).toBe(false);
  });

  it('does not keep the session when another node rejects the cookie', async () => {
    const login = auth.login('alice', 'secret-secret');
    http.expectOne('/api/v1/auth/login').flush(token('a1'));
    await flushMe();
    await login;

    const refreshed = auth.refresh();
    http.expectOne('/api/v1/auth/refresh').flush({}, { status: 401, statusText: 'Unauthorized' });
    expect(await refreshed).toBe(false);
    expect(auth.accessToken()).toBeNull();
  });

  it('does not return an expired access token', async () => {
    const done = auth.login('alice', 'secret-secret');
    http.expectOne('/api/v1/auth/login').flush(token('old', -1000));
    await Promise.resolve();
    http.expectOne('/api/v1/me').flush(ME);
    await done.catch(() => undefined);
    expect(auth.accessToken()).toBeNull();
  });

  it('records a pending logout on failure and retries logout instead of refreshing on restore', async () => {
    const login = auth.login('alice', 'secret-secret');
    http.expectOne('/api/v1/auth/login').flush(token('a1'));
    await flushMe();
    await login;

    const navigate = vi.spyOn(router, 'navigate');
    const done = auth.logout();
    const req = http.expectOne('/api/v1/auth/logout');
    expect(req.request.headers.get('X-Requested-With')).toBe('pulsequorum');
    req.flush({}, { status: 500, statusText: 'Error' });
    await done;
    expect(auth.authenticated()).toBe(false);
    expect(auth.accessToken()).toBeNull();
    expect(auth.me()).toBeNull();
    expect(dialog.closeAll).toHaveBeenCalledTimes(1);
    expect(localStorage.getItem('uc.local-logout-pending')).toBe('1');
    expect(navigate).toHaveBeenCalledWith(['/login'], { queryParams: { logoutIncomplete: 1 } });

    // Simulated page reload: restore retries logout instead of refreshing the cookie.
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({
      providers: [
        provideRouter([{ path: 'login', component: Blank }]),
        provideHttpClient(withInterceptors([authInterceptor])),
        provideHttpClientTesting(),
        { provide: MatDialog, useValue: dialog },
      ],
    });
    const nextAuth = TestBed.inject(AuthService);
    const nextHttp = TestBed.inject(HttpTestingController);
    const restored = nextAuth.restore();
    nextHttp.expectNone('/api/v1/auth/refresh');
    nextHttp
      .expectOne('/api/v1/auth/logout')
      .flush(null, { status: 204, statusText: 'No Content' });
    await restored;
    expect(nextAuth.status()).toBe('anonymous');
    expect(localStorage.getItem('uc.local-logout-pending')).toBeNull();
    nextHttp.verify();
  });

  it('discards an in-flight refresh when logout happens before it completes', async () => {
    const login = auth.login('alice', 'secret-secret');
    http.expectOne('/api/v1/auth/login').flush(token('a1'));
    await flushMe();
    await login;

    const refreshDone = auth.refresh();
    const refreshReq = http.expectOne('/api/v1/auth/refresh');

    const logoutDone = auth.logout();
    http.expectOne('/api/v1/auth/logout').flush(null, { status: 204, statusText: 'No Content' });
    await logoutDone;

    refreshReq.flush(token('stale-token'));
    expect(await refreshDone).toBe(false);
    expect(auth.authenticated()).toBe(false);
    expect(auth.accessToken()).toBeNull();
  });

  it('closes open dialogs on sessionExpired', async () => {
    await auth.sessionExpired();
    expect(dialog.closeAll).toHaveBeenCalledTimes(1);
  });

  it('keeps the pending logout marker when retryPendingLogout fails', async () => {
    localStorage.setItem('uc.local-logout-pending', '1');
    const restored = auth.restore();
    http.expectOne('/api/v1/auth/logout').flush({}, { status: 503, statusText: 'Unavailable' });
    await restored;
    expect(auth.status()).toBe('anonymous');
    expect(localStorage.getItem('uc.local-logout-pending')).toBe('1');
  });

  it('ignores localStorage errors during restore, login, and logout', async () => {
    const getSpy = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    const setSpy = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    const rmSpy = vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    try {
      const done = auth.login('alice', 'secret-secret');
      http.expectOne('/api/v1/auth/login').flush(token('a1'));
      await flushMe();
      await done;

      const out = auth.logout();
      http.expectOne('/api/v1/auth/logout').flush({}, { status: 500, statusText: 'Error' });
      await out;
      expect(auth.status()).toBe('anonymous');
    } finally {
      getSpy.mockRestore();
      setSpy.mockRestore();
      rmSpy.mockRestore();
    }
  });

  it('discards a failed refresh and stale getMe when logout happens in flight', async () => {
    const login = auth.login('alice', 'secret-secret');
    http.expectOne('/api/v1/auth/login').flush(token('a1'));
    await flushMe();
    await login;

    const refreshDone = auth.refresh();
    const refreshReq = http.expectOne('/api/v1/auth/refresh');
    const logoutDone = auth.logout();
    http.expectOne('/api/v1/auth/logout').flush(null, { status: 204, statusText: 'No Content' });
    await logoutDone;
    refreshReq.flush({}, { status: 401, statusText: 'Unauthorized' });
    expect(await refreshDone).toBe(false);
    expect(auth.status()).toBe('anonymous');

    // Stale getMe resolved after logout during login.
    const navSpy = vi.spyOn(router, 'navigateByUrl').mockResolvedValue(true);
    const login2 = auth.login('alice', 'secret-secret');
    http.expectOne('/api/v1/auth/login').flush(token('a2'));
    await Promise.resolve();
    const meReq = http.expectOne('/api/v1/me');
    const logout2 = auth.logout();
    http.expectOne('/api/v1/auth/logout').flush(null, { status: 204, statusText: 'No Content' });
    await logout2;
    meReq.flush(ME);
    await login2;
    expect(auth.authenticated()).toBe(false);
    navSpy.mockRestore();
  });
});

describe('safeReturnUrl', () => {
  it.each([
    ['/monitors/1', '/monitors/1'],
    ['/incidents?x=1', '/incidents?x=1'],
    ['//evil.example', '/'],
    ['/\\evil.example', '/'],
    ['https://evil.example', '/'],
    ['javascript:alert(1)', '/'],
    ['', '/'],
    [undefined, '/'],
    ['/login', '/'],
    ['/setup?x', '/'],
  ])('%s -> %s', (input, want) => {
    expect(safeReturnUrl(input)).toBe(want);
  });
});

describe('displayNameFor', () => {
  const profile: Me = {
    id: 'u1',
    username: 'alice',
    displayName: 'Alice L.',
    tenantId: 't1',
    roles: ['tenant-viewer'],
    authMode: 'oidc',
  };
  const noDisplayName: Me = { ...profile, displayName: undefined };

  it.each([
    ['local', { name: 'Claim Name' }, profile, 'Alice L.'],
    ['local', null, noDisplayName, 'alice'],
    [
      'oidc',
      { name: 'Full Name', preferred_username: 'p', email: 'e@x.test' },
      profile,
      'Full Name',
    ],
    ['oidc', { preferred_username: 'p', email: 'e@x.test' }, profile, 'p'],
    ['oidc', { email: 'e@x.test' }, profile, 'e@x.test'],
    ['oidc', { name: ' ', preferred_username: '', email: ' ' }, profile, 'Alice L.'],
    ['oidc', { name: 7 }, profile, 'Alice L.'],
    ['oidc', { sub: '8f0c2e6a-1111' }, noDisplayName, 'alice'],
    ['oidc', null, profile, 'Alice L.'],
    ['oidc', null, null, ''],
  ])('%s, claims %j -> %s', (mode, claims, me, want) => {
    expect(displayNameFor(mode, claims, me)).toBe(want);
  });
});
