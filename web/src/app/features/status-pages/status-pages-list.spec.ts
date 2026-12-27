// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { signal } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { MatDialog } from '@angular/material/dialog';
import { NEVER, of, throwError } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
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
  await flushMicrotasks();
  fixture.detectChanges();
  return fixture;
}

function root(fixture: ComponentFixture<StatusPagesList>): HTMLElement {
  return fixture.nativeElement as HTMLElement;
}

/** Lets the promise chains of the component run to their next request, without timers. */
async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 20; i++) {
    await Promise.resolve();
  }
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

describe('StatusPagesList actions', () => {
  let answer: boolean;
  let dialogOpen: ReturnType<typeof vi.fn>;
  let api: {
    listStatusPages: ReturnType<typeof vi.fn>;
    setStatusPagePublished: ReturnType<typeof vi.fn>;
    deleteStatusPage: ReturnType<typeof vi.fn>;
  };
  let fixture: ComponentFixture<StatusPagesList>;

  async function settle(): Promise<void> {
    await fixture.whenStable();
    fixture.detectChanges();
  }

  async function mount(): Promise<void> {
    fixture = TestBed.createComponent(StatusPagesList);
    fixture.detectChanges();
    await settle();
  }

  function button(label: string): HTMLButtonElement | undefined {
    return [...root(fixture).querySelectorAll('button')].find(
      (b) => b.getAttribute('aria-label') === label,
    );
  }

  beforeEach(() => {
    TestBed.resetTestingModule();
    answer = true;
    dialogOpen = vi.fn((_dialog: unknown, _config?: unknown) => ({
      afterClosed: () => of(answer),
    }));
    api = {
      listStatusPages: vi.fn(() => of([])),
      setStatusPagePublished: vi.fn((id: string, body: { published: boolean }) =>
        of(page({ id, published: body.published })),
      ),
      deleteStatusPage: vi.fn(() => of(undefined)),
    };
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
        { provide: StatusPagesService, useValue: api },
        { provide: MatDialog, useValue: { open: dialogOpen } },
        {
          provide: AuthService,
          useValue: {
            canEdit: signal(true).asReadonly(),
            canAdmin: signal(true).asReadonly(),
          },
        },
        { provide: ConfigService, useValue: { apiBaseUrl: () => '' } },
      ],
    });
  });

  afterEach(() => {
    fixture?.destroy();
    TestBed.resetTestingModule();
  });

  it('shows the loading text while the pages are requested', () => {
    api.listStatusPages.mockReturnValueOnce(NEVER);
    fixture = TestBed.createComponent(StatusPagesList);
    fixture.detectChanges();

    expect(root(fixture).textContent).toContain('common.loading');
  });

  it('shows the load error and loads the pages again on retry', async () => {
    api.listStatusPages
      .mockReturnValueOnce(throwError(() => new Error('offline')))
      .mockReturnValueOnce(of([page({ title: 'Ops' })]));
    await mount();

    expect(root(fixture).querySelector('[role="alert"]')?.textContent).toContain(
      'statusPages.errors.load',
    );
    [...root(fixture).querySelectorAll('button')]
      .find((b) => b.textContent.includes('common.retry'))
      ?.click();
    await settle();

    expect(root(fixture).querySelector('.card__title')?.textContent).toContain('Ops');
  });

  it('sorts the pages by title', async () => {
    api.listStatusPages.mockReturnValueOnce(
      of([page({ id: 'z', title: 'Zeta' }), page({ id: 'a', title: 'Alpha' })]),
    );
    await mount();

    const titles = [...root(fixture).querySelectorAll('.card__title')].map((t) =>
      t.textContent.trim(),
    );
    expect(titles).toEqual(['Alpha', 'Zeta']);
  });

  it('publishes a draft after confirmation and shows it as published', async () => {
    api.listStatusPages.mockReturnValueOnce(
      of([page({ id: 'd1', title: 'Draft', published: false })]),
    );
    await mount();

    button('statusPages.list.publishNamed')?.click();
    await settle();

    expect(api.setStatusPagePublished).toHaveBeenCalledWith('d1', { published: true });
    expect(root(fixture).textContent).toContain('statusPages.list.published');
  });

  it('unpublishes a published page after confirmation', async () => {
    api.listStatusPages.mockReturnValueOnce(
      of([page({ id: 'p1', title: 'Live', published: true })]),
    );
    await mount();

    button('statusPages.list.unpublishNamed')?.click();
    await settle();

    expect(api.setStatusPagePublished).toHaveBeenCalledWith('p1', { published: false });
    expect(root(fixture).textContent).toContain('statusPages.list.draft');
  });

  it('keeps the state when the publication is not confirmed', async () => {
    api.listStatusPages.mockReturnValueOnce(
      of([page({ id: 'd1', title: 'Draft', published: false })]),
    );
    await mount();
    answer = false;

    button('statusPages.list.publishNamed')?.click();
    await settle();

    expect(api.setStatusPagePublished).not.toHaveBeenCalled();
  });

  it('shows the action error when the publication fails', async () => {
    api.listStatusPages.mockReturnValueOnce(
      of([page({ id: 'd1', title: 'Draft', published: false })]),
    );
    api.setStatusPagePublished.mockReturnValueOnce(throwError(() => new Error('nope')));
    await mount();

    button('statusPages.list.publishNamed')?.click();
    await settle();

    expect(root(fixture).querySelector('[role="alert"]')?.textContent).toContain(
      'statusPages.errors.action',
    );
  });

  it('deletes a page after confirmation and removes its card', async () => {
    api.listStatusPages.mockReturnValueOnce(
      of([page({ id: 'x1', title: 'Old' }), page({ id: 'x2', title: 'Keep' })]),
    );
    await mount();

    // Sorted by title: Keep first, Old second.
    const deletes = [
      ...root(fixture).querySelectorAll<HTMLButtonElement>(
        'button[aria-label="statusPages.list.deleteNamed"]',
      ),
    ];
    deletes[1]?.click();
    await settle();

    expect(api.deleteStatusPage).toHaveBeenCalledWith('x1');
    const titles = [...root(fixture).querySelectorAll('.card__title')].map((t) =>
      t.textContent.trim(),
    );
    expect(titles).toEqual(['Keep']);
  });

  it('keeps the page and shows the action error when the deletion fails', async () => {
    api.listStatusPages.mockReturnValueOnce(of([page({ id: 'x1', title: 'Old' })]));
    api.deleteStatusPage.mockReturnValueOnce(throwError(() => new Error('nope')));
    await mount();

    button('statusPages.list.deleteNamed')?.click();
    await settle();

    expect(root(fixture).querySelector('[role="alert"]')?.textContent).toContain(
      'statusPages.errors.action',
    );
    expect(root(fixture).querySelector('.card__title')?.textContent).toContain('Old');
  });
});
