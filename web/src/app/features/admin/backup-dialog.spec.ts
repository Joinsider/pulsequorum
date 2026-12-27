// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse, HttpHeaders, HttpResponse } from '@angular/common/http';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { MatDialogRef } from '@angular/material/dialog';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { Observable, of, Subject, throwError } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ClusterService } from '../../api/gen/endpoints/cluster/cluster.service';
import { BackupDialog } from './backup-dialog';

const KEY_A = 'age1' + 'q'.repeat(58);
const KEY_B = 'age1' + 'p'.repeat(58);

/** A problem body delivered as a blob, as the blob-typed export call receives it. */
function problemError(status: number, body: Record<string, unknown>): HttpErrorResponse {
  return new HttpErrorResponse({
    status,
    error: new Blob([JSON.stringify({ type: 'about:blank', title: 'x', status, ...body })], {
      type: 'application/problem+json',
    }),
  });
}

function backupResponse(headers: Record<string, string>): HttpResponse<Blob> {
  return new HttpResponse<Blob>({
    body: new Blob(['age-encrypted-bytes'], { type: 'application/octet-stream' }),
    headers: new HttpHeaders(headers),
    status: 200,
  });
}

describe('BackupDialog', () => {
  let fixture: ComponentFixture<BackupDialog> | undefined;
  let api: { createBackup: ReturnType<typeof vi.fn> };
  let ref: { close: ReturnType<typeof vi.fn> };
  let downloads: { href: string; download: string }[];
  let createObjectURL: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    api = { createBackup: vi.fn(() => of(backupResponse({}))) };
    ref = { close: vi.fn() };
    downloads = [];
    createObjectURL = vi.fn(() => 'blob:pulsequorum-test');
    // jsdom has no object URLs; the component only needs a URL to point the link at.
    URL.createObjectURL = createObjectURL as unknown as typeof URL.createObjectURL;
    URL.revokeObjectURL = vi.fn();
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      downloads.push({ href: this.href, download: this.download });
    });

    TestBed.configureTestingModule({
      imports: [
        BackupDialog,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        { provide: ClusterService, useValue: api },
        { provide: MatDialogRef, useValue: ref },
      ],
    });
  });

  afterEach(() => {
    fixture?.destroy();
    fixture = undefined;
    vi.restoreAllMocks();
  });

  function create(): BackupDialog {
    fixture = TestBed.createComponent(BackupDialog);
    fixture.detectChanges();
    return fixture.componentInstance;
  }

  function el(testId: string): HTMLElement | null {
    return (fixture?.nativeElement as HTMLElement).querySelector(`[data-testid="${testId}"]`);
  }

  function submitButton(): HTMLButtonElement {
    return el('backup-submit') as HTMLButtonElement;
  }

  function text(): string {
    return (fixture?.nativeElement as HTMLElement).textContent ?? '';
  }

  function setRecipients(value: string): void {
    const area = el('backup-recipients') as HTMLTextAreaElement;
    area.value = value;
    area.dispatchEvent(new Event('input'));
    area.dispatchEvent(new Event('blur'));
    fixture?.detectChanges();
  }

  function toggleMetrics(): void {
    const box = (fixture?.nativeElement as HTMLElement).querySelector<HTMLInputElement>(
      'mat-checkbox input',
    );
    box?.click();
    fixture?.detectChanges();
  }

  /** Lets the call and the FileReader that reads a blob error body finish. */
  async function settle(): Promise<void> {
    for (let i = 0; i < 20; i++) {
      await new Promise((resolve) => setTimeout(resolve, 5));
      fixture?.detectChanges();
    }
  }

  it('renders the recipient field, the metrics option and the passphrase note', () => {
    create();
    expect(el('backup-recipients')).not.toBeNull();
    expect(el('backup-include-metrics')).not.toBeNull();
    expect(el('backup-metrics-since')).toBeNull();
    expect(text()).toContain('admin.backup.passphraseNote');
  });

  it('keeps submit disabled while no recipient is entered', () => {
    create();
    expect(submitButton().disabled).toBe(true);
    setRecipients('   ');
    expect(submitButton().disabled).toBe(true);
    expect(text()).toContain('admin.backup.recipients.required');
  });

  it('refuses a value that is not an age public key and never calls the API', () => {
    create();
    setRecipients(`${KEY_A}\nnot-a-key`);
    expect(submitButton().disabled).toBe(true);
    expect(text()).toContain('admin.backup.recipients.invalid');
    submitButton().click();
    expect(api.createBackup).not.toHaveBeenCalled();
  });

  it('posts the recipients without metricsSince when metrics are off', async () => {
    create();
    setRecipients(`${KEY_A}\n${KEY_B}`);
    expect(submitButton().disabled).toBe(false);
    submitButton().click();
    await settle();

    expect(api.createBackup).toHaveBeenCalledWith(
      { recipients: [KEY_A, KEY_B], includeMetrics: false },
      { observe: 'response' },
    );
  });

  it('sends the chosen period only with includeMetrics', async () => {
    create();
    setRecipients(KEY_A);
    toggleMetrics();
    expect(el('backup-metrics-since')).not.toBeNull();
    (
      fixture?.componentInstance as unknown as {
        form: { controls: { metricsSince: { setValue(v: string): void } } };
      }
    ).form.controls.metricsSince.setValue('720h');
    fixture?.detectChanges();
    submitButton().click();
    await settle();

    expect(api.createBackup.mock.calls[0][0]).toEqual({
      recipients: [KEY_A],
      includeMetrics: true,
      metricsSince: '720h',
    });
  });

  it('sends no period for all metrics', async () => {
    create();
    setRecipients(KEY_A);
    toggleMetrics();
    submitButton().click();
    await settle();

    const body = api.createBackup.mock.calls[0][0] as Record<string, unknown>;
    expect(body).toEqual({ recipients: [KEY_A], includeMetrics: true });
    expect(body).not.toHaveProperty('metricsSince');
  });

  it('shows progress and disables submit while the export runs', async () => {
    const pending = new Subject<HttpResponse<Blob>>();
    api.createBackup.mockReturnValue(pending.asObservable() as Observable<HttpResponse<Blob>>);
    create();
    setRecipients(KEY_A);
    submitButton().click();
    fixture?.detectChanges();

    expect(el('backup-progress')).not.toBeNull();
    expect(submitButton().disabled).toBe(true);

    pending.next(backupResponse({ 'X-Backup-Id': 'b-1' }));
    pending.complete();
    await settle();
    expect(el('backup-progress')).toBeNull();
  });

  it('downloads the blob under the Content-Disposition name and shows the backup id', async () => {
    create();
    api.createBackup.mockReturnValue(
      of(
        backupResponse({
          'Content-Disposition': 'attachment; filename="pulsequorum-b-7.ucbak"',
          'X-Backup-Id': 'b-7',
        }),
      ),
    );
    setRecipients(KEY_A);
    submitButton().click();
    await settle();

    expect(createObjectURL).toHaveBeenCalledWith(expect.any(Blob));
    expect(downloads).toEqual([
      { href: 'blob:pulsequorum-test', download: 'pulsequorum-b-7.ucbak' },
    ]);
    expect(el('backup-id')?.textContent).toContain('b-7');
    expect(el('backup-submit')).toBeNull();
    expect(text()).toContain('admin.backup.done');
  });

  it('falls back to the backup id for the file name', async () => {
    create();
    api.createBackup.mockReturnValue(of(backupResponse({ 'X-Backup-Id': 'b-9' })));
    setRecipients(KEY_A);
    submitButton().click();
    await settle();

    expect(downloads[0].download).toBe('pulsequorum-b-9.ucbak');
  });

  it('shows a busy message on 429 and starts no download', async () => {
    create();
    api.createBackup.mockReturnValue(
      throwError(() => problemError(429, { title: 'Too Many Requests' })),
    );
    setRecipients(KEY_A);
    submitButton().click();
    await settle();

    expect(text()).toContain('admin.backup.error.busy');
    expect(downloads).toEqual([]);
    expect(submitButton().disabled).toBe(false);
  });

  it('puts 422 field errors of the recipients on the recipient field', async () => {
    create();
    api.createBackup.mockReturnValue(
      throwError(() =>
        problemError(422, {
          title: 'Unprocessable Content',
          errors: [{ field: '/recipients/0', message: 'not an age public key' }],
        }),
      ),
    );
    setRecipients(KEY_A);
    submitButton().click();
    await settle();

    expect(text()).toContain('not an age public key');
    expect(text()).not.toContain('admin.backup.error.invalid');
    expect(submitButton().disabled).toBe(true);
  });

  it('shows the generic 422 message when the field error cannot be placed', async () => {
    create();
    api.createBackup.mockReturnValue(
      throwError(() => problemError(422, { title: 'Unprocessable Content', detail: 'bad body' })),
    );
    setRecipients(KEY_A);
    submitButton().click();
    await settle();

    expect(text()).toContain('admin.backup.error.invalid');
    expect(text()).toContain('bad body');
  });

  it('shows the not-caught-up message on 503', async () => {
    create();
    api.createBackup.mockReturnValue(throwError(() => problemError(503, { title: 'Unavailable' })));
    setRecipients(KEY_A);
    submitButton().click();
    await settle();

    expect(text()).toContain('admin.backup.error.unavailable');
  });

  it('shows the forbidden message on 403', async () => {
    create();
    api.createBackup.mockReturnValue(throwError(() => problemError(403, { title: 'Forbidden' })));
    setRecipients(KEY_A);
    submitButton().click();
    await settle();

    expect(text()).toContain('admin.error.forbidden');
    expect(downloads).toEqual([]);
  });

  it('never logs the recipients', async () => {
    const log = vi.spyOn(console, 'log').mockImplementation(() => undefined);
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    const error = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    create();
    api.createBackup.mockReturnValue(throwError(() => status(500)));
    setRecipients(KEY_A);
    submitButton().click();
    await settle();

    for (const spy of [log, warn, error]) {
      expect(JSON.stringify(spy.mock.calls)).not.toContain(KEY_A);
    }
  });
});

function status(code: number): HttpErrorResponse {
  return new HttpErrorResponse({ status: code, error: undefined });
}
