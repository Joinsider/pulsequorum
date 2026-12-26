// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { Route, Routes } from '@angular/router';
import { describe, expect, it } from 'vitest';
import { routes } from './app.routes';

/**
 * Every lazy route must resolve to a component or to child routes. A wrong import
 * path would only fail when a user opens the page, so the test opens each one.
 */
async function resolveRoute(route: Route, trail: string): Promise<number> {
  const here = `${trail}/${route.path ?? ''}`;
  let count = 0;
  if (route.loadComponent) {
    const component = await route.loadComponent();
    expect(component, here).toBeTruthy();
    count++;
  }
  if (route.loadChildren) {
    const children = (await route.loadChildren()) as Routes;
    expect(Array.isArray(children), here).toBe(true);
    for (const child of children) {
      count += await resolveRoute(child, here);
    }
  }
  for (const child of route.children ?? []) {
    count += await resolveRoute(child, here);
  }
  return count;
}

describe('app routes', () => {
  it('resolves every lazy page and its child routes', async () => {
    let pages = 0;
    for (const route of routes) {
      pages += await resolveRoute(route, '');
    }

    expect(pages).toBeGreaterThan(20);
  });

  it('keeps the sign-in and status pages outside the authenticated shell', () => {
    const paths = routes.map((r) => r.path);
    expect(paths).toEqual(expect.arrayContaining(['login', 'setup', 'auth/callback', 'status']));
  });
});
