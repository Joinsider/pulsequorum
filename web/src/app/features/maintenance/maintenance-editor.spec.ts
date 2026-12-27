// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { FormGroup } from '@angular/forms';
import { Router, provideRouter } from '@angular/router';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MaintenanceEditor } from './maintenance-editor';

/** Internal members are read through bracket access, the way the template reaches them. */
type EditorInternals = {
  form: FormGroup;
  save: () => Promise<void>;
  zoneOptions: () => string[];
};

const MONITORS_URL = '/api/v1/monitors';

/** A loaded one-time window with two monitors, one of which no longer exists. */
const EXISTING_WINDOW = {
  id: 'mw1',
  name: 'Nightly',
  description: 'Database patching',
  active: true,
  monitorIds: ['m1', 'gone'],
  schedule: {
    kind: 'once',
    timezone: 'UTC',
    startsAt: '2026-07-01T10:00:00Z',
    endsAt: '2026-07-01T12:00:00Z',
  },
};

const MONITOR_PAGE = {
  items: [
    { id: 'm1', name: 'Web' },
    { id: 'm2', name: 'Database' },
  ],
  nextCursor: null,
};

describe('MaintenanceEditor', () => {
  let fixture: ComponentFixture<MaintenanceEditor>;
  let http: HttpTestingController;
  let editor: EditorInternals;
  let navigate: ReturnType<typeof vi.spyOn>;

  /** Lets the promise chain of the component (monitor loading, save) run to its next request. */
  async function tick(): Promise<void> {
    for (let i = 0; i < 10; i++) {
      await Promise.resolve();
    }
    fixture.detectChanges();
  }

  function start(maintenanceId?: string): void {
    fixture = TestBed.createComponent(MaintenanceEditor);
    if (maintenanceId) {
      fixture.componentRef.setInput('maintenanceId', maintenanceId);
    }
    fixture.detectChanges();
    editor = fixture.componentInstance as unknown as EditorInternals;
  }

  /** Answers the monitor request (and the window request when editing) and renders the form. */
  async function loadForm(window?: unknown): Promise<void> {
    await tick();
    http.expectOne((r) => r.url === MONITORS_URL).flush(MONITOR_PAGE);
    if (window !== undefined) {
      http.expectOne((r) => r.url === '/api/v1/maintenance/mw1').flush(window);
    }
    await tick();
  }

  function el(): HTMLElement {
    return fixture.nativeElement as HTMLElement;
  }

  function textOf(): string {
    return el().textContent ?? '';
  }

  /** The checkbox input of the monitor list entry with this name. */
  function boxFor(name: string): HTMLInputElement | undefined {
    return (
      [...el().querySelectorAll('.monitor-list mat-checkbox')]
        .find((c) => c.textContent.includes(name))
        ?.querySelector('input') ?? undefined
    );
  }

  function buttonWithText(text: string): HTMLButtonElement | undefined {
    return [...el().querySelectorAll('button')].find((b) => b.textContent.includes(text));
  }

  beforeEach(async () => {
    await TestBed.configureTestingModule({
      imports: [
        MaintenanceEditor,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [provideHttpClient(), provideHttpClientTesting(), provideRouter([])],
    }).compileComponents();
    http = TestBed.inject(HttpTestingController);
    navigate = vi.spyOn(TestBed.inject(Router), 'navigateByUrl').mockResolvedValue(true);
  });

  afterEach(() => {
    http.verify();
    TestBed.resetTestingModule();
  });

  describe('new window', () => {
    beforeEach(async () => {
      start();
      await loadForm();
    });

    it('writes the cron expression of a weekly preset and follows its inputs', () => {
      const f = editor.form;
      f.controls['kind'].setValue('recurring');
      f.controls['preset'].setValue('weekly');
      expect(f.controls['cron'].value).toBe('0 3 * * 0');
      f.controls['time'].setValue('03:30');
      f.controls['weekday'].setValue(2);
      expect(f.controls['cron'].value).toBe('30 3 * * 2');
    });

    it('switches the preset to custom when the cron expression is edited by hand', () => {
      const f = editor.form;
      f.controls['kind'].setValue('recurring');
      f.controls['preset'].setValue('daily');
      f.controls['cron'].setValue('*/15 * * * *');
      expect(f.controls['preset'].value).toBe('custom');
      expect(f.controls['cron'].valid).toBe(true);
    });

    it('flags an invalid cron expression and a duration out of range', () => {
      const f = editor.form;
      f.controls['kind'].setValue('recurring');
      f.controls['preset'].setValue('custom');
      f.controls['cron'].setValue('61 * * * *');
      f.controls['durationMinutes'].setValue(0);
      expect(f.controls['cron'].errors).toEqual({ cron: true });
      expect(f.controls['durationMinutes'].errors).toEqual({ range: true });
    });

    it('rejects a one-time window whose end is not after its start, and does not submit', async () => {
      const f = editor.form;
      f.controls['name'].setValue('Patch night');
      f.controls['startsAt'].setValue('2026-07-01T10:00');
      f.controls['endsAt'].setValue('2026-07-01T09:00');
      expect(f.controls['endsAt'].errors).toEqual({ order: true });
      await editor.save();
      http.expectNone((r) => r.method === 'POST');
    });

    it('shows the validation message and the field texts instead of submitting an invalid form', async () => {
      editor.form.controls['name'].setValue('');
      await editor.save();
      await tick();

      expect(textOf()).toContain('maintenance.errors.validation');
      expect(textOf()).toContain('maintenance.errors.required');
      http.expectNone((r) => r.method === 'POST');
    });

    it('shows the one-time fields by default and the recurring fields after switching', () => {
      expect(textOf()).toContain('maintenance.editor.startsAt');
      expect(textOf()).not.toContain('maintenance.editor.cron');

      buttonWithText('maintenance.editor.recurring')?.click();
      fixture.detectChanges();

      expect(textOf()).toContain('maintenance.editor.cron');
      expect(textOf()).not.toContain('maintenance.editor.startsAt');
    });

    it('shows the weekday and time fields for the weekly preset and hides the time for custom', () => {
      editor.form.controls['kind'].setValue('recurring');
      editor.form.controls['preset'].setValue('weekly');
      fixture.detectChanges();
      expect(textOf()).toContain('maintenance.editor.weekday');
      expect(textOf()).toContain('maintenance.editor.time');

      editor.form.controls['preset'].setValue('custom');
      fixture.detectChanges();
      expect(textOf()).not.toContain('maintenance.editor.weekday');
      expect(textOf()).not.toContain('maintenance.editor.time');
    });

    it('shows the day of the month for the monthly preset', () => {
      editor.form.controls['kind'].setValue('recurring');
      editor.form.controls['preset'].setValue('monthly');
      fixture.detectChanges();
      expect(textOf()).toContain('maintenance.editor.dayOfMonth');
      expect(textOf()).not.toContain('maintenance.editor.weekday');
    });

    it('suggests time zones that contain the typed text, at most 100', () => {
      editor.form.controls['timezone'].setValue('berlin');
      fixture.detectChanges();
      const zones = editor.zoneOptions();
      expect(zones).toContain('Europe/Berlin');
      expect(zones.every((z) => z.toLowerCase().includes('berlin'))).toBe(true);

      editor.form.controls['timezone'].setValue('');
      expect(editor.zoneOptions().length).toBe(100);
    });

    it('creates the window with a POST and navigates back to the list', async () => {
      const f = editor.form;
      f.controls['name'].setValue('Patch night');
      f.controls['startsAt'].setValue('2026-07-01T10:00');
      f.controls['endsAt'].setValue('2026-07-01T12:00');
      const saving = editor.save();
      const req = http.expectOne((r) => r.method === 'POST' && r.url === '/api/v1/maintenance');
      expect(req.request.body.name).toBe('Patch night');
      expect(req.request.body.monitorIds ?? []).toEqual([]);
      req.flush({ id: 'mw9' }, { status: 201, statusText: 'Created' });
      await saving;

      expect(navigate).toHaveBeenCalledWith('/maintenance');
    });

    it('does not submit a second time while a save is running', async () => {
      const f = editor.form;
      f.controls['name'].setValue('Patch night');
      f.controls['startsAt'].setValue('2026-07-01T10:00');
      f.controls['endsAt'].setValue('2026-07-01T12:00');
      const first = editor.save();
      const second = editor.save();
      http.expectOne((r) => r.method === 'POST').flush({}, { status: 201, statusText: 'Created' });
      await Promise.all([first, second]);

      expect(navigate).toHaveBeenCalledTimes(1);
    });

    it('shows the forbidden text on 403', async () => {
      fillValidOnce(editor);
      const saving = editor.save();
      http
        .expectOne((r) => r.method === 'POST')
        .flush(
          { type: 'about:blank', title: 'Forbidden', status: 403 },
          { status: 403, statusText: 'Forbidden' },
        );
      await saving;
      fixture.detectChanges();

      expect(el().querySelector('[role="alert"].notice')?.textContent).toContain(
        'maintenance.errors.forbidden',
      );
      expect(navigate).not.toHaveBeenCalled();
    });

    it('shows the server detail of a 422 that matches no field', async () => {
      fillValidOnce(editor);
      const saving = editor.save();
      http
        .expectOne((r) => r.method === 'POST')
        .flush(
          {
            type: 'about:blank',
            title: 'Validation Failed',
            status: 422,
            detail: 'Window overlaps',
          },
          { status: 422, statusText: 'Unprocessable Entity' },
        );
      await saving;
      fixture.detectChanges();

      expect(el().querySelector('[role="alert"].notice')?.textContent).toContain('Window overlaps');
    });

    it('shows the generic error text for any other failure', async () => {
      fillValidOnce(editor);
      const saving = editor.save();
      http
        .expectOne((r) => r.method === 'POST')
        .flush({}, { status: 500, statusText: 'Internal Server Error' });
      await saving;
      fixture.detectChanges();

      expect(el().querySelector('[role="alert"].notice')?.textContent).toContain('common.error');
    });

    it('maps a 422 field error of the schedule onto the flat control', async () => {
      const f = editor.form;
      f.controls['name'].setValue('Patch night');
      f.controls['startsAt'].setValue('2026-07-01T10:00');
      f.controls['endsAt'].setValue('2026-07-01T12:00');
      const saving = editor.save();
      http
        .expectOne((r) => r.method === 'POST' && r.url === '/api/v1/maintenance')
        .flush(
          {
            type: 'about:blank',
            title: 'Validation Failed',
            status: 422,
            errors: [{ field: '/schedule/timezone', message: 'unknown time zone Mars/Base' }],
          },
          { status: 422, statusText: 'Unprocessable Entity' },
        );
      await saving;
      expect(f.controls['timezone'].errors).toEqual({ server: 'unknown time zone Mars/Base' });
    });

    it('shows the server text of a mapped field error in the field', async () => {
      const f = editor.form;
      f.controls['name'].setValue('Patch night');
      f.controls['startsAt'].setValue('2026-07-01T10:00');
      f.controls['endsAt'].setValue('2026-07-01T12:00');
      const saving = editor.save();
      http
        .expectOne((r) => r.method === 'POST')
        .flush(
          {
            type: 'about:blank',
            title: 'Validation Failed',
            status: 422,
            errors: [{ field: '/schedule/timezone', message: 'unknown time zone Mars/Base' }],
          },
          { status: 422, statusText: 'Unprocessable Entity' },
        );
      await saving;
      fixture.detectChanges();

      expect(textOf()).toContain('unknown time zone Mars/Base');
    });

    it('selects monitors only when not all monitors are selected', async () => {
      expect(textOf()).not.toContain('maintenance.editor.searchMonitors');

      const allMonitors = el().querySelector<HTMLInputElement>('mat-checkbox input');
      allMonitors?.click();
      fixture.detectChanges();

      expect(textOf()).toContain('maintenance.editor.searchMonitors');
      expect(textOf()).toContain('Web');
      expect(textOf()).toContain('Database');
    });

    it('adds and removes a monitor from the selection and narrows the list by search', () => {
      el().querySelector<HTMLInputElement>('mat-checkbox input')?.click();
      fixture.detectChanges();

      const boxes = () => [
        ...el().querySelectorAll<HTMLInputElement>('.monitor-list mat-checkbox input'),
      ];
      const web = () => boxFor('Web');
      web()?.click();
      fixture.detectChanges();
      expect(editor.form.controls['monitorIds'].value).toEqual(['m1']);

      web()?.click();
      fixture.detectChanges();
      expect(editor.form.controls['monitorIds'].value).toEqual([]);

      boxFor('Database')?.click();
      const search = el().querySelector<HTMLInputElement>('input[type="search"]');
      if (search) {
        search.value = 'data';
        search.dispatchEvent(new Event('input'));
      }
      fixture.detectChanges();

      expect(boxes()).toHaveLength(1);
      expect(editor.form.controls['monitorIds'].value).toEqual(['m2']);
      expect(el().querySelector('.monitor-list')?.textContent).toContain('Database');
      expect(el().querySelector('.monitor-list')?.textContent).not.toContain('Web');
    });

    it('shows the empty text when no monitor matches the search', () => {
      el().querySelector<HTMLInputElement>('mat-checkbox input')?.click();
      fixture.detectChanges();
      const search = el().querySelector<HTMLInputElement>('input[type="search"]');
      if (search) {
        search.value = 'no such monitor';
        search.dispatchEvent(new Event('input'));
      }
      fixture.detectChanges();

      expect(el().querySelector('.monitor-list')?.textContent).toContain(
        'maintenance.editor.noMonitors',
      );
    });
  });

  describe('editing an existing window', () => {
    beforeEach(() => {
      start('mw1');
    });

    it('loads the window with the title of the edit page', async () => {
      await loadForm(EXISTING_WINDOW);

      expect(textOf()).toContain('maintenance.editor.editTitle');
      expect(editor.form.controls['name'].value).toBe('Nightly');
    });

    it('fills the form and tells the user which monitors were dropped', async () => {
      await loadForm(EXISTING_WINDOW);

      expect(editor.form.controls['allMonitors'].value).toBe(false);
      expect(editor.form.controls['monitorIds'].value).toEqual(['m1']);
      expect(textOf()).toContain('maintenance.editor.droppedMonitors');
    });

    it('updates the window with a PUT', async () => {
      await loadForm(EXISTING_WINDOW);
      const saving = editor.save();
      const req = http.expectOne((r) => r.method === 'PUT' && r.url === '/api/v1/maintenance/mw1');
      expect(req.request.body.name).toBe('Nightly');
      req.flush({}, { status: 200, statusText: 'OK' });
      await saving;

      expect(navigate).toHaveBeenCalledWith('/maintenance');
    });

    it('shows the loading state until the window is loaded', async () => {
      fixture.detectChanges();
      expect(textOf()).toContain('common.loading');

      await loadForm(EXISTING_WINDOW);
      expect(textOf()).not.toContain('common.loading');
    });

    it('offers a retry after a failed load and renders the form after a successful one', async () => {
      await tick();
      http
        .expectOne((r) => r.url === MONITORS_URL)
        .flush({}, { status: 500, statusText: 'Internal Server Error' });
      http.expectOne((r) => r.url === '/api/v1/maintenance/mw1').flush(EXISTING_WINDOW);
      await tick();

      expect(textOf()).toContain('maintenance.errors.load');
      buttonWithText('common.retry')?.click();
      await loadForm(EXISTING_WINDOW);

      expect(textOf()).toContain('maintenance.editor.general');
      expect(textOf()).not.toContain('maintenance.errors.load');
    });
  });
});

/** Fills the one-time fields with a valid window, so that save() sends a request. */
function fillValidOnce(editor: EditorInternals): void {
  const f = editor.form;
  f.controls['name'].setValue('Patch night');
  f.controls['startsAt'].setValue('2026-07-01T10:00');
  f.controls['endsAt'].setValue('2026-07-01T12:00');
}
