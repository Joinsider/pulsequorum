// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { signal } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { MatDialog } from '@angular/material/dialog';
import { NEVER, Observable, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NotificationsService } from '../../api/gen/endpoints/notifications/notifications.service';
import { NotificationChannel } from '../../api/gen/model';
import { AuthService } from '../../core/auth/auth.service';
import { ChannelsPage } from './channels-page';

const CHANNEL: NotificationChannel = {
  id: '6f1c7a2e-0000-4000-8000-000000000001',
  name: 'Ops Telegram',
  kind: 'shoutrrr',
  maskedUrl: 'telegram://***@telegram?chats=@ops',
  events: ['down', 'up'],
  isDefault: true,
  state: 'failing',
  lastError: 'HTTP 500',
  createdAt: '2026-10-01T10:00:00Z',
};

const WEBHOOK: NotificationChannel = {
  id: '6f1c7a2e-0000-4000-8000-000000000002',
  name: 'Hook',
  kind: 'webhook',
  webhook: {
    url: 'https://hooks.example.org/in',
    headers: { Authorization: '***' },
  },
  events: ['down'],
  isDefault: false,
  state: 'ok',
  createdAt: '2026-10-01T10:00:00Z',
};

interface Setup {
  list: Observable<NotificationChannel[]>;
  canAdmin?: boolean;
}

function setup({ list, canAdmin = true }: Setup): ComponentFixture<ChannelsPage> {
  TestBed.configureTestingModule({
    imports: [
      ChannelsPage,
      TranslocoTestingModule.forRoot({
        langs: { en: {} },
        translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
      }),
    ],
    providers: [
      provideRouter([]),
      {
        provide: NotificationsService,
        useValue: {
          listNotificationChannels: () => list,
          testNotificationChannel: () => of({ delivered: true, durationMs: 42 }),
          deleteNotificationChannel: () => of(undefined),
        },
      },
      { provide: AuthService, useValue: { canAdmin: signal(canAdmin).asReadonly() } },
    ],
  });
  const fixture = TestBed.createComponent(ChannelsPage);
  fixture.detectChanges();
  return fixture;
}

function text(fixture: ComponentFixture<ChannelsPage>): string {
  return (fixture.nativeElement as HTMLElement).textContent ?? '';
}

describe('ChannelsPage', () => {
  beforeEach(() => {
    TestBed.resetTestingModule();
  });

  it('lists channels with masked targets and never shows header values', () => {
    const fixture = setup({ list: of([CHANNEL, WEBHOOK]) });
    const content = text(fixture);

    expect(content).toContain('Ops Telegram');
    expect(content).toContain('telegram://***@telegram?chats=@ops');
    expect(content).toContain('https://hooks.example.org/in');
    expect(content).toContain('HTTP 500');
    expect(content).not.toContain('Authorization');
  });

  it('shows the empty state when there are no channels', () => {
    const fixture = setup({ list: of([]) });
    expect(text(fixture)).toContain('channels.empty');
  });

  it('shows an error with a retry button when loading fails', () => {
    const fixture = setup({ list: throwError(() => new HttpErrorResponse({ status: 500 })) });
    const element = fixture.nativeElement as HTMLElement;

    expect(element.querySelector('[role="alert"]')).not.toBeNull();
    expect(element.textContent).toContain('common.retry');
  });

  it('hides the admin actions for non-admin users', () => {
    const fixture = setup({ list: of([CHANNEL]), canAdmin: false });
    const content = text(fixture);

    expect(content).not.toContain('channels.test');
    expect(content).not.toContain('common.delete');
    expect(content).not.toContain('channels.new');
  });

  it('shows admin actions for admins', () => {
    const fixture = setup({ list: of([CHANNEL]) });
    expect(text(fixture)).toContain('channels.test');
  });
});

describe('ChannelsPage actions', () => {
  let fixture: ComponentFixture<ChannelsPage>;
  let answer: boolean;
  let api: {
    list: ReturnType<typeof vi.fn>;
    test: ReturnType<typeof vi.fn>;
    remove: ReturnType<typeof vi.fn>;
  };

  async function mount(): Promise<void> {
    fixture = TestBed.createComponent(ChannelsPage);
    fixture.detectChanges();
    await fixture.whenStable();
    fixture.detectChanges();
  }

  function button(label: string): HTMLButtonElement | undefined {
    return [...(fixture.nativeElement as HTMLElement).querySelectorAll('button')].find((b) =>
      b.textContent.includes(label),
    );
  }

  beforeEach(() => {
    TestBed.resetTestingModule();
    answer = true;
    api = {
      list: vi.fn(() => of([CHANNEL, WEBHOOK])),
      test: vi.fn(() => of({ delivered: true, durationMs: 42 })),
      remove: vi.fn(() => of(undefined)),
    };
    TestBed.configureTestingModule({
      imports: [
        ChannelsPage,
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
      providers: [
        provideRouter([]),
        {
          provide: NotificationsService,
          useValue: {
            listNotificationChannels: api.list,
            testNotificationChannel: api.test,
            deleteNotificationChannel: api.remove,
          },
        },
        { provide: AuthService, useValue: { canAdmin: signal(true).asReadonly() } },
        {
          provide: MatDialog,
          useValue: { open: () => ({ afterClosed: () => of(answer) }) },
        },
      ],
    });
  });

  it('reports a successful test with its duration', async () => {
    await mount();
    button('channels.test')?.click();
    await fixture.whenStable();
    fixture.detectChanges();

    expect(api.test).toHaveBeenCalledWith(CHANNEL.id);
    expect(text(fixture)).toContain('channels.testOk');
  });

  it('reports a delivery that failed with the error of the channel', async () => {
    api.test.mockReturnValueOnce(of({ delivered: false, error: 'connection refused' }));
    await mount();
    button('channels.test')?.click();
    await fixture.whenStable();
    fixture.detectChanges();

    expect(fixture.nativeElement.querySelector('.test--fail')?.textContent).toContain(
      'channels.testFailed',
    );
  });

  it('reports a delivery that failed without an error text as a failed request', async () => {
    api.test.mockReturnValueOnce(of({ delivered: false }));
    await mount();
    button('channels.test')?.click();
    await fixture.whenStable();
    fixture.detectChanges();

    expect(text(fixture)).toContain('channels.testRequestFailed');
  });

  it('reports a test whose request itself fails as a failed request', async () => {
    api.test.mockReturnValueOnce(throwError(() => new HttpErrorResponse({ status: 500 })));
    await mount();
    button('channels.test')?.click();
    await fixture.whenStable();
    fixture.detectChanges();

    expect(text(fixture)).toContain('channels.testRequestFailed');
  });

  it('disables the test button while the test runs', async () => {
    api.test.mockReturnValueOnce(NEVER);
    await mount();
    button('channels.test')?.click();
    fixture.detectChanges();

    expect(button('channels.testing')?.disabled).toBe(true);
  });

  it('deletes a channel after confirmation and reports it', async () => {
    await mount();
    button('common.delete')?.click();
    await fixture.whenStable();
    fixture.detectChanges();

    expect(api.remove).toHaveBeenCalledWith(CHANNEL.id);
    expect(text(fixture)).toContain('channels.deleted');
    expect(text(fixture)).not.toContain('Ops Telegram');
  });

  it('keeps the channel when the deletion is not confirmed', async () => {
    await mount();
    answer = false;
    button('common.delete')?.click();
    await fixture.whenStable();

    expect(api.remove).not.toHaveBeenCalled();
  });

  it('shows the error of a failed deletion and keeps the channel', async () => {
    api.remove.mockReturnValueOnce(throwError(() => new HttpErrorResponse({ status: 500 })));
    await mount();
    button('common.delete')?.click();
    await fixture.whenStable();
    fixture.detectChanges();

    const notice = fixture.nativeElement.querySelector('.notice--error');
    expect(notice).not.toBeNull();
    expect(text(fixture)).toContain('Ops Telegram');
  });
});
