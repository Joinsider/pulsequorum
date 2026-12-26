// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { FormArray, FormGroup } from '@angular/forms';
import { provideRouter } from '@angular/router';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { of, throwError } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { StatusPagesService } from '../../api/gen/endpoints/status-pages/status-pages.service';
import { MonitorsService } from '../../api/gen/endpoints/monitors/monitors.service';
import {
  Monitor,
  MonitorPage,
  StatusPage,
  StatusPageInput,
  StatusPageInputLanguage,
} from '../../api/gen/model';
import { StatusPagesEditor } from './status-pages-editor';

type EditorInternals = {
  form: FormGroup;
  save: () => Promise<void>;
  slugEdited: boolean;
  addGroup: () => void;
  addMonitor: (group: FormGroup, groupIndex: number, monitor: Monitor) => void;
};

const MONITORS: Monitor[] = [
  { id: 'm1', name: 'Website' } as Monitor,
  { id: 'm2', name: 'API Gateway' } as Monitor,
];

const EXISTING: StatusPage = {
  id: 'sp-1',
  slug: 'status-berlin',
  title: 'Status Berlin',
  description: 'Öffentlich',
  language: StatusPageInputLanguage.de,
  timezone: 'Europe/Berlin',
  published: true,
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
};

/** Problem details as the API answers them. */
function problem(status: number, body: Record<string, unknown>): HttpErrorResponse {
  return new HttpErrorResponse({
    status,
    error: { type: 'about:blank', title: 'Problem', status, ...body },
  });
}

/** Lets the promise chains of the component run to their next request, without timers. */
async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 20; i++) {
    await Promise.resolve();
  }
}

describe('StatusPagesEditor', () => {
  let fixture: ComponentFixture<StatusPagesEditor>;
  let editor: EditorInternals;
  let api: {
    getStatusPage: ReturnType<typeof vi.fn>;
    createStatusPage: ReturnType<typeof vi.fn>;
    updateStatusPage: ReturnType<typeof vi.fn>;
  };

  /** Renders the editor, optionally for an existing page, and waits for the load. */
  async function render(id?: string): Promise<void> {
    fixture = TestBed.createComponent(StatusPagesEditor);
    if (id) {
      fixture.componentRef.setInput('statusPageId', id);
    }
    fixture.detectChanges();
    await flushMicrotasks();
    fixture.detectChanges();
    editor = fixture.componentInstance as unknown as EditorInternals;
  }

  beforeEach(() => {
    api = {
      getStatusPage: vi.fn(() => of(EXISTING)),
      createStatusPage: vi.fn((input: StatusPageInput) => of({ ...EXISTING, ...input })),
      updateStatusPage: vi.fn((_id: string, input: StatusPageInput) =>
        of({ ...EXISTING, ...input }),
      ),
    };
    TestBed.configureTestingModule({
      imports: [
        StatusPagesEditor,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        provideRouter([]),
        { provide: StatusPagesService, useValue: api },
        {
          provide: MonitorsService,
          useValue: {
            listMonitors: () => of({ items: MONITORS, nextCursor: null } as unknown as MonitorPage),
          },
        },
      ],
    });
  });

  afterEach(() => {
    fixture?.destroy();
    TestBed.resetTestingModule();
  });

  function groups(): FormArray {
    return editor.form.get('groups') as FormArray;
  }

  function entries(groupIndex: number): FormArray {
    return groups().at(groupIndex).get('entries') as FormArray;
  }

  function fillBasics(title = 'Status Berlin'): void {
    editor.form.get('title')?.setValue(title);
  }

  it('suggests the slug from the title while the slug was not edited by hand', async () => {
    await render();
    fillBasics('Größe & Übersicht');

    expect(editor.form.get('slug')?.value).toBe('groesse-uebersicht');
    fillBasics('Größe Status');
    expect(editor.form.get('slug')?.value).toBe('groesse-status');
  });

  it('stops suggesting the slug once the user types into the slug field', async () => {
    await render();
    fillBasics('Status Berlin');

    const slugInput = fixture.nativeElement.querySelector(
      'input[formControlName="slug"]',
    ) as HTMLInputElement;
    slugInput.value = 'mein-eigener';
    slugInput.dispatchEvent(new Event('input'));
    expect(editor.slugEdited).toBe(true);

    fillBasics('Ganz anderer Titel');
    expect(editor.form.get('slug')?.value).toBe('mein-eigener');
  });

  it('keeps the stored slug of an existing page when its title changes', async () => {
    await render('sp-1');
    expect(editor.form.get('slug')?.value).toBe('status-berlin');

    fillBasics('Umbenannt');
    expect(editor.form.get('slug')?.value).toBe('status-berlin');
  });

  it('loads an existing page into the form, with its groups and entries', async () => {
    await render('sp-1');

    expect(editor.form.get('title')?.value).toBe('Status Berlin');
    expect(groups()).toHaveLength(1);
    expect(entries(0)).toHaveLength(2);
    expect(entries(0).at(1).get('name')?.value).toBe('API');
    expect(fixture.nativeElement.textContent).toContain('statusPages.editor.publishedNote');
  });

  it('creates a page with the trimmed values and sends it as a new page', async () => {
    await render();
    fillBasics('  Status Berlin  ');
    editor.form.get('timezone')?.setValue('Europe/Berlin');
    editor.addGroup();
    groups().at(0).get('name')?.setValue('Web');
    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[1]);

    await editor.save();

    expect(api.createStatusPage).toHaveBeenCalledTimes(1);
    const body = api.createStatusPage.mock.calls[0][0] as StatusPageInput;
    expect(body).toEqual({
      slug: 'status-berlin',
      title: 'Status Berlin',
      language: 'en',
      timezone: 'Europe/Berlin',
      groups: [{ name: 'Web', entries: [{ monitorId: 'm2', name: 'API Gateway' }] }],
    });
    expect(api.updateStatusPage).not.toHaveBeenCalled();
  });

  it('updates an existing page and does not send a request for an invalid form', async () => {
    await render('sp-1');
    fillBasics('');
    await editor.save();
    expect(api.updateStatusPage).not.toHaveBeenCalled();

    fillBasics('Neu');
    await editor.save();
    expect(api.updateStatusPage).toHaveBeenCalledWith(
      'sp-1',
      expect.objectContaining({ title: 'Neu' }),
    );
  });

  it('adds the same monitor twice as two entries with the monitor name as public name', async () => {
    await render();
    editor.addGroup();
    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[0]);
    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[0]);

    expect(entries(0)).toHaveLength(2);
    expect(entries(0).at(0).get('name')?.value).toBe('Website');
    expect(entries(0).at(1).get('monitorId')?.value).toBe('m1');
  });

  it('shows a 422 field error of an entry name at that field', async () => {
    await render();
    fillBasics('Status Berlin');
    editor.form.get('timezone')?.setValue('Europe/Berlin');
    editor.addGroup();
    groups().at(0).get('name')?.setValue('Web');
    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[0]);
    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[1]);
    api.createStatusPage.mockReturnValueOnce(
      throwError(() =>
        problem(422, {
          errors: [{ field: '/groups/0/entries/1/name', message: 'name is reserved' }],
        }),
      ),
    );

    await editor.save();

    expect(entries(0).at(1).get('name')?.errors).toEqual({ server: 'name is reserved' });
    expect(entries(0).at(0).get('name')?.errors).toBeNull();
    expect(editor.form.get('title')?.errors).toBeNull();
  });

  it('puts a field error of the general data on its field', async () => {
    await render();
    fillBasics('Status Berlin');
    editor.form.get('timezone')?.setValue('Europe/Berlin');
    api.createStatusPage.mockReturnValueOnce(
      throwError(() => problem(422, { errors: [{ field: '/title', message: 'title is taken' }] })),
    );

    await editor.save();

    expect(editor.form.get('title')?.errors).toEqual({ server: 'title is taken' });
  });

  it('shows a 409 for the address at the slug field', async () => {
    await render();
    fillBasics('Status Berlin');
    editor.form.get('timezone')?.setValue('Europe/Berlin');
    api.createStatusPage.mockReturnValueOnce(throwError(() => problem(409, { title: 'Conflict' })));

    await editor.save();

    expect(editor.form.get('slug')?.errors).toEqual({
      server: 'statusPages.errors.slugTaken',
    });
  });

  it('refuses a 21st group', async () => {
    await render();
    for (let i = 0; i < 20; i++) {
      editor.addGroup();
    }
    expect(groups()).toHaveLength(20);
    editor.addGroup();
    expect(groups()).toHaveLength(20);
  });

  it('marks the slug as invalid when it breaks the rule', async () => {
    await render();
    editor.form.get('slug')?.setValue('ab');
    expect(editor.form.get('slug')?.errors).toEqual({ slugLength: true });
    editor.form.get('slug')?.setValue('-abc');
    expect(editor.form.get('slug')?.errors).toEqual({ slugPattern: true });
    editor.form.get('slug')?.setValue('abc-');
    expect(editor.form.get('slug')?.errors).toEqual({ slugPattern: true });
    editor.form.get('slug')?.setValue('abc');
    expect(editor.form.get('slug')?.errors).toBeNull();
  });

  /** A valid new page with the given groups (name and monitors), rendered and filled. */
  async function renderValidNewPage(groupNames: string[]): Promise<void> {
    await render();
    fillBasics('Status Berlin');
    editor.form.get('timezone')?.setValue('Europe/Berlin');
    for (const name of groupNames) {
      editor.addGroup();
      groups()
        .at(groups().length - 1)
        .get('name')
        ?.setValue(name);
    }
    fixture.detectChanges();
  }

  function element(selector: string): HTMLElement[] {
    return [...(fixture.nativeElement as HTMLElement).querySelectorAll<HTMLElement>(selector)];
  }

  it('shows the load error and loads the page again on retry', async () => {
    api.getStatusPage.mockReturnValueOnce(throwError(() => problem(500, {})));
    await render('sp-1');

    expect(fixture.nativeElement.textContent).toContain('statusPages.errors.loadOne');
    element('button')
      .find((b) => b.textContent.includes('common.retry'))
      ?.click();
    await flushMicrotasks();
    fixture.detectChanges();

    expect(api.getStatusPage).toHaveBeenCalledTimes(2);
    expect(editor.form.get('title')?.value).toBe('Status Berlin');
  });

  it('moves a group down and up, and disables the moves at the ends', async () => {
    await renderValidNewPage(['First', 'Second']);

    const down = element('button[aria-label="statusPages.editor.moveGroupDown"]');
    const up = element('button[aria-label="statusPages.editor.moveGroupUp"]');
    expect((up[0] as HTMLButtonElement).disabled).toBe(true);
    expect((down[1] as HTMLButtonElement).disabled).toBe(true);

    (down[0] as HTMLButtonElement).click();
    fixture.detectChanges();
    expect(groups().at(0).get('name')?.value).toBe('Second');

    (
      element('button[aria-label="statusPages.editor.moveGroupUp"]')[1] as HTMLButtonElement
    ).click();
    fixture.detectChanges();
    expect(groups().at(0).get('name')?.value).toBe('First');
  });

  it('removes a group and an entry', async () => {
    await renderValidNewPage(['Web', 'Api']);
    editor.form.get('title')?.setValue('Status Berlin');

    (
      element('button[aria-label="statusPages.editor.removeGroup"]')[1] as HTMLButtonElement
    ).click();
    fixture.detectChanges();
    expect(groups()).toHaveLength(1);

    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[0]);
    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[1]);
    fixture.detectChanges();
    (
      element('button[aria-label="statusPages.editor.removeEntry"]')[0] as HTMLButtonElement
    ).click();
    fixture.detectChanges();
    expect(entries(0)).toHaveLength(1);
    expect(entries(0).at(0).get('monitorId')?.value).toBe('m2');
  });

  it('moves an entry within its group', async () => {
    await renderValidNewPage(['Web']);
    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[0]);
    editor.addMonitor(groups().at(0) as FormGroup, 0, MONITORS[1]);
    fixture.detectChanges();

    (
      element('button[aria-label="statusPages.editor.moveEntryDown"]')[0] as HTMLButtonElement
    ).click();
    fixture.detectChanges();

    expect(entries(0).at(0).get('monitorId')?.value).toBe('m2');
    expect(entries(0).at(1).get('monitorId')?.value).toBe('m1');
  });

  it('finds monitors by the search text of a group and adds one of them', async () => {
    await renderValidNewPage(['Web']);
    const search = element('.picker input[type="search"]')[0] as HTMLInputElement;
    search.value = 'gateway';
    search.dispatchEvent(new Event('input'));
    fixture.detectChanges();

    const add = element('button[aria-label="statusPages.editor.addToGroup"]');
    expect(add).toHaveLength(1);
    expect(fixture.nativeElement.textContent).toContain('API Gateway');
    (add[0] as HTMLButtonElement).click();
    fixture.detectChanges();

    expect(entries(0)).toHaveLength(1);
    expect(entries(0).at(0).get('name')?.value).toBe('API Gateway');
    expect(groups().at(0).get('search')?.value).toBe('');
  });

  it('says when no monitor matches the search text', async () => {
    await renderValidNewPage(['Web']);
    const search = element('.picker input[type="search"]')[0] as HTMLInputElement;
    search.value = 'nothing like this';
    search.dispatchEvent(new Event('input'));
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('statusPages.editor.noMonitorMatch');
  });

  it('shows the empty text of a group without entries', async () => {
    await renderValidNewPage(['Web']);

    expect(fixture.nativeElement.textContent).toContain('statusPages.editor.noEntries');
  });

  it('shows the general limit texts of the groups', async () => {
    await renderValidNewPage(['Web']);
    groups().setErrors({ groups: true, entries: true });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('statusPages.errors.groups');
    expect(fixture.nativeElement.textContent).toContain('statusPages.errors.entries');
  });

  it('shows the general error when the save fails for another reason', async () => {
    api.createStatusPage.mockReturnValueOnce(throwError(() => problem(500, {})));
    await renderValidNewPage(['Web']);

    await editor.save();
    fixture.detectChanges();

    expect(element('.notice[role="alert"]')).toHaveLength(1);
    expect(api.createStatusPage).toHaveBeenCalledTimes(1);
  });
});
