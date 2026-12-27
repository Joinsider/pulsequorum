// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { FormGroup } from '@angular/forms';
import { MAT_DIALOG_DATA, MatDialog, MatDialogRef } from '@angular/material/dialog';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { of } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  JoinTokenDialog,
  JoinTokenDialogData,
  joinTokenErrorKey,
  openJoinTokenDialog,
} from './join-token-dialog';

describe('joinTokenErrorKey', () => {
  it.each([
    [403, 'admin.error.forbidden'],
    [422, 'admin.joinToken.error.invalid'],
    [503, 'admin.error.unavailable'],
    [500, 'admin.error.generic'],
    [undefined, 'admin.error.generic'],
  ])('maps status %s to %s', (status, key) => {
    expect(joinTokenErrorKey(status)).toBe(key);
  });
});

describe('JoinTokenDialog', () => {
  let fixture: ComponentFixture<JoinTokenDialog>;
  let http: HttpTestingController;
  let close: ReturnType<typeof vi.fn>;

  function open(data: JoinTokenDialogData = {}): void {
    TestBed.configureTestingModule({
      imports: [
        JoinTokenDialog,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        { provide: MAT_DIALOG_DATA, useValue: data },
        { provide: MatDialogRef, useValue: { close } },
      ],
    });
    http = TestBed.inject(HttpTestingController);
    fixture = TestBed.createComponent(JoinTokenDialog);
    fixture.detectChanges();
  }

  function el(): HTMLElement {
    return fixture.nativeElement as HTMLElement;
  }

  function text(): string {
    return el().textContent ?? '';
  }

  function button(label: string): HTMLButtonElement | undefined {
    return [...el().querySelectorAll('button')].find((b) => b.textContent.includes(label));
  }

  function form(): FormGroup {
    return (fixture.componentInstance as unknown as { form: FormGroup }).form;
  }

  function createToken(): void {
    button('admin.joinToken.create')?.click();
    fixture.detectChanges();
  }

  beforeEach(() => {
    close = vi.fn();
  });

  afterEach(() => {
    TestBed.resetTestingModule();
    http.verify();
  });

  it('explains the token and offers to create one with the default lifetime', () => {
    open();

    expect(text()).toContain('admin.joinToken.intro');
    expect(form().controls['ttlMinutes'].value).toBe(60);
    expect(button('admin.joinToken.create')?.disabled).toBe(false);
  });

  it('shows the hint of the caller above the form', () => {
    open({ hintKey: 'admin.cluster.replaceHint' });

    expect(el().querySelector('[role="note"]')?.textContent).toContain('admin.cluster.replaceHint');
  });

  it('disables the create button for a lifetime outside the bounds and shows the rule', () => {
    open();
    form().controls['ttlMinutes'].setValue(0);
    fixture.detectChanges();

    expect(button('admin.joinToken.create')?.disabled).toBe(true);
    expect(text()).toContain('admin.joinToken.ttlHint');
  });

  it('sends nothing for an invalid lifetime', () => {
    open();
    form().controls['ttlMinutes'].setValue(5000);
    createToken();

    http.expectNone((r) => r.method === 'POST');
  });

  it('creates a voter token with the chosen lifetime, shows it once and closes with true', async () => {
    open({ joinAddress: '10.0.0.5:7946' });
    form().controls['ttlMinutes'].setValue(15);
    createToken();
    const req = http.expectOne({ method: 'POST', url: '/api/v1/admin/join-tokens' });
    expect(req.request.body).toEqual({ role: 'voter', ttlMinutes: 15 });
    req.flush({ token: 'tok-abc-123', expiresAt: '2030-01-01T00:00:00Z' });
    await fixture.whenStable();
    fixture.detectChanges();

    const token = el().querySelector<HTMLTextAreaElement>('textarea[data-testid="join-token"]');
    expect(token?.value).toBe('tok-abc-123');
    expect(text()).toContain('admin.joinToken.onceOnly');
    expect(text()).toContain('CLUSTER_JOIN=10.0.0.5:7946');
    expect(text()).toContain('admin.joinToken.expires');
    expect(form().disabled).toBe(true);
    expect(button('admin.joinToken.create')).toBeUndefined();

    button('admin.joinToken.done')?.click();
    expect(close).toHaveBeenCalledWith(true);
  });

  it('names any voter in the join line when no address is known', async () => {
    open();
    createToken();
    http
      .expectOne({ method: 'POST', url: '/api/v1/admin/join-tokens' })
      .flush({ token: 'tok', expiresAt: '2030-01-01T00:00:00Z' });
    await fixture.whenStable();
    fixture.detectChanges();

    expect(text()).toContain('CLUSTER_JOIN=admin.joinToken.anyVoter');
  });

  it('copies the token and confirms the copy', async () => {
    open();
    createToken();
    http
      .expectOne({ method: 'POST', url: '/api/v1/admin/join-tokens' })
      .flush({ token: 'tok', expiresAt: '2030-01-01T00:00:00Z' });
    await fixture.whenStable();
    fixture.detectChanges();

    const component = fixture.componentInstance as unknown as { onCopied: (ok: boolean) => void };
    component.onCopied(true);
    fixture.detectChanges();

    expect(text()).toContain('admin.joinToken.copied');
  });

  it('closes without a token with false', () => {
    open();
    button('common.cancel')?.click();

    expect(close).toHaveBeenCalledWith(false);
  });

  it.each([
    [403, 'admin.error.forbidden'],
    [422, 'admin.joinToken.error.invalid'],
    [503, 'admin.error.unavailable'],
    [500, 'admin.error.generic'],
  ])('shows the text for status %s and keeps the form usable', async (status, key) => {
    open();
    createToken();
    http
      .expectOne({ method: 'POST', url: '/api/v1/admin/join-tokens' })
      .flush(
        { type: 'about:blank', title: 'Problem', status, detail: 'server says no' },
        { status, statusText: 'Problem' },
      );
    await fixture.whenStable();
    fixture.detectChanges();

    expect(el().querySelector('[role="alert"]')?.textContent).toContain(key);
    expect(el().querySelector('[role="alert"] .detail')?.textContent).toContain('server says no');
    expect(button('admin.joinToken.create')?.disabled).toBe(false);
    expect(close).not.toHaveBeenCalled();
  });

  it('does not send a second request while one is running', () => {
    open();
    createToken();
    const component = fixture.componentInstance as unknown as { create: () => Promise<void> };
    void component.create();
    http
      .expectOne({ method: 'POST', url: '/api/v1/admin/join-tokens' })
      .flush({ token: 'tok', expiresAt: '2030-01-01T00:00:00Z' });
  });
});

describe('openJoinTokenDialog', () => {
  it('resolves to true when a token was issued', async () => {
    const open = vi.fn((_dialog: unknown, _config?: unknown) => ({ afterClosed: () => of(true) }));
    await expect(openJoinTokenDialog({ open } as unknown as MatDialog)).resolves.toBe(true);
    expect(open.mock.calls[0]?.[1]).toMatchObject({ disableClose: true, data: {} });
  });

  it('resolves to false when the dialog closed without a token', async () => {
    const open = vi.fn((_dialog: unknown, _config?: unknown) => ({
      afterClosed: () => of(undefined),
    }));
    await expect(
      openJoinTokenDialog({ open } as unknown as MatDialog, { joinAddress: 'a:1' }),
    ).resolves.toBe(false);
    expect(open.mock.calls[0]?.[1]).toMatchObject({ data: { joinAddress: 'a:1' } });
  });
});
