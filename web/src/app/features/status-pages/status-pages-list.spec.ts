// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { signal } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { of } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { StatusPagesService } from '../../api/gen/endpoints/status-pages/status-pages.service';
import { StatusPage, StatusPageInputLanguage } from '../../api/gen/model';
import { AuthService } from '../../core/auth/auth.service';
import { ConfigService } from '../../core/config/config.service';
import { StatusPagesList } from './status-pages-list';

function page(overrides: Partial<StatusPage>): StatusPage {
  return {
    id: 'sp-1',
    slug: 'berlin',
    title: 'Status Berlin',
    language: StatusPageInputLanguage.de,
    timezone: 'Europe/Berlin',
    published: false,
    groups: [
      {
        name: 'Web',
        entries: [
          { monitorId: 'm1', name: 'Website' },
          { monitorId: 'm2', name: 'API' },
        ],
      },
    ],
    createdAt: '2026-10-01T10:00:00Z',
    updatedAt: '2026-10-01T10:00:00Z',
    ...overrides,
  };
}

interface Setup {
  pages: StatusPage[];
  canEdit?: boolean;
  canAdmin?: boolean;
}

async function setup({
  pages,
  canEdit = true,
  canAdmin = true,
}: Setup): Promise<ComponentFixture<StatusPagesList>> {
  TestBed.configureTestingModule({
    imports: [
      StatusPagesList,
      TranslocoTestingModule.forRoot({
        langs: { en: {} },
        translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
      }),
    ],
    providers: [
      provideRouter([]),
      {
        provide: StatusPagesService,
        useValue: {
          listStatusPages: () => of(pages),
          setStatusPagePublished: () => of(pages[0]),
          deleteStatusPage: () => of(undefined),
        },
      },
      {
        provide: AuthService,
        useValue: {
          canEdit: signal(canEdit).asReadonly(),
          canAdmin: signal(canAdmin).asReadonly(),
        },
      },
      { provide: ConfigService, useValue: { apiBaseUrl: () => 'https://node.example.test' } },
    ],
  });
  const fixture = TestBed.createComponent(StatusPagesList);
  fixture.detectChanges();
  // The list loads asynchronously; let the load settle before reading the DOM.
  await new Promise((resolve) => setTimeout(resolve));
  fixture.detectChanges();
  return fixture;
}

function root(fixture: ComponentFixture<StatusPagesList>): HTMLElement {
  return fixture.nativeElement as HTMLElement;
}

describe('StatusPagesList', () => {
  let fixture: ComponentFixture<StatusPagesList> | undefined;

  beforeEach(() => {
    TestBed.resetTestingModule();
  });

  afterEach(() => {
    fixture?.destroy();
    fixture = undefined;
  });

  it('links to the public page in a new tab only when the page is published', async () => {
    fixture = await setup({
      pages: [
        page({ id: 'live', slug: 'live', title: 'Live', published: true }),
        page({ id: 'draft', slug: 'draft', title: 'Draft', published: false }),
      ],
    });
    const links = [...root(fixture).querySelectorAll<HTMLAnchorElement>('a[target="_blank"]')];

    expect(links).toHaveLength(1);
    expect(links[0].getAttribute('href')).toBe('https://node.example.test/status/live');
    expect(links[0].getAttribute('rel')).toBe('noopener noreferrer');
  });

  it('shows the state as text, not only as colour', async () => {
    fixture = await setup({
      pages: [
        page({ id: 'live', slug: 'live', title: 'Live', published: true }),
        page({ id: 'draft', slug: 'draft', title: 'Draft', published: false }),
      ],
    });
    const items = [...root(fixture).querySelectorAll<HTMLElement>('li.card')];
    const chipOf = (title: string) =>
      items.find((li) => li.querySelector('h2')?.textContent === title)?.querySelector('.chip');

    expect(chipOf('Live')?.textContent).toContain('statusPages.list.published');
    expect(chipOf('Draft')?.textContent).toContain('statusPages.list.draft');
  });

  it('shows the publish and unpublish buttons to admins', async () => {
    fixture = await setup({ pages: [page({ published: false })], canAdmin: true });

    expect(
      root(fixture).querySelector('[aria-label="statusPages.list.publishNamed"]'),
    ).not.toBeNull();
  });

  it('hides the publish button from editors, who can still edit and delete', async () => {
    fixture = await setup({ pages: [page({ published: false })], canEdit: true, canAdmin: false });
    const element = root(fixture);

    expect(element.querySelector('[aria-label="statusPages.list.publishNamed"]')).toBeNull();
    expect(element.querySelector('[aria-label="statusPages.list.unpublishNamed"]')).toBeNull();
    expect(element.querySelector('[aria-label="statusPages.list.editNamed"]')).not.toBeNull();
    expect(element.querySelector('[aria-label="statusPages.list.deleteNamed"]')).not.toBeNull();
  });

  it('hides edit and delete from viewers', async () => {
    fixture = await setup({ pages: [page({ published: true })], canEdit: false, canAdmin: false });
    const element = root(fixture);

    expect(element.querySelector('[aria-label="statusPages.list.editNamed"]')).toBeNull();
    expect(element.querySelector('[aria-label="statusPages.list.deleteNamed"]')).toBeNull();
    expect(element.querySelector('[aria-label="statusPages.list.openNamed"]')).not.toBeNull();
  });

  it('counts the entries of all groups', async () => {
    fixture = await setup({
      pages: [
        page({
          groups: [
            { name: 'A', entries: [{ monitorId: 'm1', name: 'x' }] },
            {
              name: 'B',
              entries: [
                { monitorId: 'm1', name: 'y' },
                { monitorId: 'm2', name: 'z' },
              ],
            },
          ],
        }),
      ],
    });

    expect(root(fixture).textContent).toContain('statusPages.list.entryCount');
  });

  it('offers creating a page in the empty state to editors', async () => {
    fixture = await setup({ pages: [], canEdit: true });
    expect(root(fixture).querySelector('a[href="/status-pages/new"]')).not.toBeNull();
    expect(root(fixture).textContent).toContain('statusPages.empty.title');
  });

  it('explains the feature without a create button to viewers in the empty state', async () => {
    fixture = await setup({ pages: [], canEdit: false, canAdmin: false });
    expect(root(fixture).textContent).toContain('statusPages.empty.text');
    expect(root(fixture).querySelector('a[href="/status-pages/new"]')).toBeNull();
  });
});
