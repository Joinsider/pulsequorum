// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse, HttpHeaders } from '@angular/common/http';
import { describe, expect, it } from 'vitest';
import { authErrorKey } from './auth-error';

describe('authErrorKey', () => {
  it.each([
    [0, 'auth.error.offline'],
    [401, 'auth.error.invalidCredentials'],
    [403, 'auth.error.setupToken'],
    [404, 'auth.error.localDisabled'],
    [409, 'auth.error.setupDone'],
    [422, 'auth.error.weakPassword'],
    [503, 'auth.error.unavailable'],
    [500, 'auth.error.unexpected'],
  ])('maps status %s to a translation key, not to the server text', (status, key) => {
    const err = new HttpErrorResponse({ status, error: { detail: 'server text' } });
    expect(authErrorKey(err)).toEqual({ key });
  });

  it('treats an error that is not an HTTP error as unexpected', () => {
    expect(authErrorKey(new Error('boom'))).toEqual({ key: 'auth.error.unexpected' });
  });

  it('passes the Retry-After seconds of a throttled request on', () => {
    const err = new HttpErrorResponse({
      status: 429,
      headers: new HttpHeaders({ 'Retry-After': '30' }),
    });
    expect(authErrorKey(err)).toEqual({ key: 'auth.error.throttled', retryAfter: 30 });
  });

  it('leaves the wait out when a throttled request has no usable Retry-After', () => {
    const err = new HttpErrorResponse({ status: 429 });
    expect(authErrorKey(err)).toEqual({ key: 'auth.error.throttled', retryAfter: undefined });
  });
});
