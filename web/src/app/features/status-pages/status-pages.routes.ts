// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { inject } from '@angular/core';
import { CanActivateFn, Router, Routes } from '@angular/router';
import { AuthService } from '../../core/auth/auth.service';
import { StatusPagesEditor } from './status-pages-editor';
import { StatusPagesList } from './status-pages-list';

/** Only roles that may change status pages reach the editor (convenience; the server enforces it). */
const editGuard: CanActivateFn = async () => {
  const auth = inject(AuthService);
  await auth.restore();
  return auth.canEdit() ? true : inject(Router).createUrlTree(['/status-pages']);
};

export const routes: Routes = [
  { path: '', component: StatusPagesList },
  { path: 'new', canActivate: [editGuard], component: StatusPagesEditor },
  { path: ':statusPageId', canActivate: [editGuard], component: StatusPagesEditor },
];
