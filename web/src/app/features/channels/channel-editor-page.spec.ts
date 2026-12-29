// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { signal } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NotificationsService } from '../../api/gen/endpoints/notifications/notifications.service';
import {
  NotificationChannel,
  NotificationChannelInput,
  NotificationKind,
} from '../../api/gen/model';
import { AuthService } from '../../core/auth/auth.service';
import { ChannelEditorPage } from './channel-editor-page';

const SHOUTRRR: NotificationChannel = {
  id: '6f1c7a2e-0000-4000-8000-000000000001',
  name: 'Ops Telegram',
  kind: 'shoutrrr',
  maskedUrl: 'telegram://***@telegram?chats=@ops',
  events: ['down', 'up'],
  isDefault: false,
  state: 'ok',
  createdAt: '2026-10-01T10:00:00Z',
};

const WEBHOOK: NotificationChannel = {
  id: '6f1c7a2e-0000-4000-8000-000000000002',
  name: 'Hook',
  kind: 'webhook',
  webhook: {
    url: 'https://hooks.example.org/in',
    method: 'PUT',
    headers: { Authorization: '***' },
  },
  events: ['down'],
  isDefault: true,
  state: 'ok',
  createdAt: '2026-10-01T10:00:00Z',
};

interface Api {
  get?: NotificationChannel;
  create: ReturnType<typeof vi.fn>;
  update: ReturnType<typeof vi.fn>;
}

function setup(channel: NotificationChannel | null): {
  fixture: ComponentFixture<ChannelEditorPage>;
  api: Api;
} {
  const api: Api = {
    get: channel ?? undefined,
    create: vi.fn(() => of({ ...SHOUTRRR })),
    update: vi.fn(() => of({ ...SHOUTRRR })),
  };
  TestBed.configureTestingModule({
    imports: [
      ChannelEditorPage,
      TranslocoTestingModule.forRoot({
        langs: { en: {} },
        translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
      }),
    ],
    providers: [
      provideRouter([{ path: '**', children: [] }]),
      {
        provide: NotificationsService,
        useValue: {
          getNotificationChannel: () => of(channel as NotificationChannel),
          createNotificationChannel: api.create,
          updateNotificationChannel: api.update,
        },
      },
      { provide: AuthService, useValue: { canAdmin: signal(true).asReadonly() } },
    ],
  });
  const fixture = TestBed.createComponent(ChannelEditorPage);
  if (channel) {
    fixture.componentRef.setInput('channelId', channel.id);
  }
  fixture.detectChanges();
  return { fixture, api };
}

/** The component instance behind the fixture, typed for the test helpers. */
function component(fixture: ComponentFixture<ChannelEditorPage>): ChannelEditorPage {
  return fixture.componentInstance;
}

function lastInput(mock: ReturnType<typeof vi.fn>): NotificationChannelInput {
  // create(input) and update(id, input): the payload is always the last argument.
  return mock.mock.calls.at(-1)?.at(-1) as NotificationChannelInput;
}

describe('ChannelEditorPage', () => {
  beforeEach(() => {
    TestBed.resetTestingModule();
  });

  it('omits url on update when the stored Shoutrrr destination is kept', () => {
    const { fixture, api } = setup(SHOUTRRR);
    component(fixture)['submit']();

    expect(api.update).toHaveBeenCalledOnce();
    const input = lastInput(api.update);
    expect(input.url).toBeUndefined();
    expect(input.kind).toBe('shoutrrr');
    expect(input.name).toBe('Ops Telegram');
    expect(input.events).toEqual(['down', 'up']);
  });

  it('sends the built url on update only after the user replaces the destination', () => {
    const { fixture, api } = setup(SHOUTRRR);
    const page = component(fixture);
    page['startReplace']();
    page['shoutrrrChoice'].setValue('discord');
    page['fieldControl']('token').setValue('tok/en');
    page['fieldControl']('id').setValue('4242');
    page['submit']();

    expect(lastInput(api.update).url).toBe('discord://tok%2Fen@4242');
  });

  it('requires a destination when creating a Shoutrrr channel', () => {
    const { fixture, api } = setup(null);
    const page = component(fixture);
    page['form'].controls.name.setValue('New');
    page['submit']();

    expect(api.create).not.toHaveBeenCalled();
    expect(page['shoutrrrError']()).not.toBeNull();
  });

  it('creates a Shoutrrr channel with the built url', () => {
    const { fixture, api } = setup(null);
    const page = component(fixture);
    page['form'].controls.name.setValue('Mail');
    page['shoutrrrChoice'].setValue('gotify');
    page['fieldControl']('host').setValue('gotify.local');
    page['fieldControl']('token').setValue('a/b');
    page['submit']();

    expect(lastInput(api.create)).toMatchObject({
      name: 'Mail',
      kind: 'shoutrrr',
      url: 'gotify://gotify.local/a%2Fb',
      events: ['down', 'up', 'flapping', 'channel_failed', 'probe_offline'],
    });
  });

  it('keeps the stored webhook headers masked and omits unknown values', () => {
    const { fixture, api } = setup(WEBHOOK);
    component(fixture)['submit']();

    expect(api.update).toHaveBeenCalledOnce();
    const input = lastInput(api.update);
    expect(input.url).toBeUndefined();
    expect(input.webhook).toEqual({
      url: 'https://hooks.example.org/in',
      method: 'PUT',
      headers: { Authorization: '***' },
      bodyTemplate: undefined,
    });
  });

  it('refuses to save without at least one event', () => {
    const { fixture, api } = setup(null);
    const page = component(fixture);
    page['form'].controls.name.setValue('X');
    page['form'].controls.events.setValue({
      down: false,
      up: false,
      degraded: false,
      partial: false,
      flapping: false,
      channel_failed: false,
      probe_offline: false,
    });
    page['shoutrrrChoice'].setValue('expert');
    page['expertUrl'].setValue('ntfy://ntfy.sh/t');
    page['submit']();

    expect(api.create).not.toHaveBeenCalled();
    expect(page['formError']()).not.toBeNull();
  });

  describe('as rendered in the page', () => {
    interface Mount {
      channel?: NotificationChannel;
      canAdmin?: boolean;
      scope?: 'tenant' | 'system';
      load?: ReturnType<typeof vi.fn>;
      create?: ReturnType<typeof vi.fn>;
      update?: ReturnType<typeof vi.fn>;
    }

    function mount(options: Mount = {}) {
      const api = {
        get: options.load ?? vi.fn(() => of(options.channel as NotificationChannel)),
        create: options.create ?? vi.fn(() => of({ ...SHOUTRRR })),
        update: options.update ?? vi.fn(() => of({ ...SHOUTRRR })),
      };
      TestBed.configureTestingModule({
        imports: [
          ChannelEditorPage,
          TranslocoTestingModule.forRoot({
            langs: { en: {} },
            translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
          }),
        ],
        providers: [
          provideRouter([{ path: '**', children: [] }]),
          {
            provide: NotificationsService,
            useValue: {
              getNotificationChannel: api.get,
              createNotificationChannel: api.create,
              updateNotificationChannel: api.update,
            },
          },
          {
            provide: AuthService,
            useValue: { canAdmin: signal(options.canAdmin ?? true).asReadonly() },
          },
        ],
      });
      const fixture = TestBed.createComponent(ChannelEditorPage);
      if (options.channel) {
        fixture.componentRef.setInput('channelId', options.channel.id);
      }
      if (options.scope) {
        fixture.componentRef.setInput('scope', options.scope);
      }
      fixture.detectChanges();
      return { fixture, api, page: component(fixture) };
    }

    function text(fixture: ComponentFixture<ChannelEditorPage>): string {
      return (fixture.nativeElement as HTMLElement).textContent ?? '';
    }

    function button(fixture: ComponentFixture<ChannelEditorPage>, label: string) {
      return [...(fixture.nativeElement as HTMLElement).querySelectorAll('button')].find((b) =>
        b.textContent.includes(label),
      );
    }

    it('shows the read-only notice and no save button to viewers', () => {
      const { fixture } = mount({ channel: WEBHOOK, canAdmin: false });

      expect(text(fixture)).toContain('channels.editor.readOnly');
      expect(button(fixture, 'common.save')).toBeUndefined();
    });

    it('shows the load error and loads the channel again on retry', () => {
      const load = vi
        .fn()
        .mockReturnValueOnce(throwError(() => new HttpErrorResponse({ status: 500 })))
        .mockReturnValueOnce(of(WEBHOOK));
      const { fixture } = mount({ channel: WEBHOOK, load });

      expect(text(fixture)).toContain('common.error');
      button(fixture, 'common.retry')?.click();
      fixture.detectChanges();

      expect(load).toHaveBeenCalledTimes(2);
      expect(text(fixture)).toContain('channels.editor.webhook.title');
    });

    it('asks for a name when it is left empty', () => {
      const { fixture, api } = mount();
      button(fixture, 'common.save')?.click();
      fixture.detectChanges();

      expect(text(fixture)).toContain('channels.editor.errors.name');
      expect(api.create).not.toHaveBeenCalled();
    });

    it('creates a webhook channel with its method, body and header', () => {
      const { fixture, api, page } = mount();
      page['form'].controls.name.setValue('Hook');
      page['kindControl'].setValue(NotificationKind.webhook);
      fixture.detectChanges();
      page['form'].controls.webhook.controls.url.setValue('https://h.example/x');
      page['form'].controls.webhook.controls.method.setValue('PUT');
      page['form'].controls.webhook.controls.bodyTemplate.setValue('{"a":1}');
      page['addHeader']();
      fixture.detectChanges();
      const row = (fixture.nativeElement as HTMLElement).querySelector('.header-row');
      row?.querySelector('input[formcontrolname="key"]');
      page['headers'].at(0).get('key')?.setValue('X-Key');
      page['headers'].at(0).get('value')?.setValue('v');
      button(fixture, 'common.save')?.click();

      expect(lastInput(api.create).webhook).toMatchObject({
        url: 'https://h.example/x',
        method: 'PUT',
        headers: { 'X-Key': 'v' },
        bodyTemplate: '{"a":1}',
      });
    });

    it('explains a webhook address that is not an http address', () => {
      const { fixture, api, page } = mount();
      page['form'].controls.name.setValue('Hook');
      page['kindControl'].setValue(NotificationKind.webhook);
      page['form'].controls.webhook.controls.url.setValue('ftp://nope');
      fixture.detectChanges();
      button(fixture, 'common.save')?.click();
      fixture.detectChanges();

      expect(text(fixture)).toContain('channels.editor.errors.url');
      expect(api.create).not.toHaveBeenCalled();
    });

    it('refuses a header without a key', () => {
      const { fixture, api, page } = mount();
      page['form'].controls.name.setValue('Hook');
      page['kindControl'].setValue(NotificationKind.webhook);
      page['form'].controls.webhook.controls.url.setValue('https://h.example/x');
      page['addHeader']();
      page['headers'].at(0).get('value')?.setValue('v');
      fixture.detectChanges();
      button(fixture, 'common.save')?.click();
      fixture.detectChanges();

      expect(text(fixture)).toContain('channels.editor.errors.headerKey');
      expect(api.create).not.toHaveBeenCalled();
    });

    it('removes a header row', () => {
      const { fixture, page } = mount();
      page['kindControl'].setValue(NotificationKind.webhook);
      page['addHeader']();
      page['addHeader']();
      fixture.detectChanges();
      expect(page['headers'].length).toBe(2);

      (fixture.nativeElement as HTMLElement)
        .querySelector<HTMLButtonElement>(
          'button[aria-label="channels.editor.webhook.removeHeader"]',
        )
        ?.click();
      fixture.detectChanges();

      expect(page['headers'].length).toBe(1);
    });

    it('sends the expert URL as it is typed', () => {
      const { fixture, api, page } = mount();
      page['form'].controls.name.setValue('Ntfy');
      page['shoutrrrChoice'].setValue('expert');
      page['expertUrl'].setValue('ntfy://ntfy.sh/t');
      fixture.detectChanges();
      expect(text(fixture)).toContain('channels.editor.shoutrrr.expertHint');

      button(fixture, 'common.save')?.click();

      expect(lastInput(api.create).url).toBe('ntfy://ntfy.sh/t');
    });

    it('shows the stored destination masked and the replace form after the replace action', () => {
      const { fixture, page } = mount({ channel: SHOUTRRR });

      expect(text(fixture)).toContain('telegram://***@telegram?chats=@ops');
      button(fixture, 'channels.editor.shoutrrr.replace')?.click();
      fixture.detectChanges();

      expect(page['replacing']()).toBe(true);
      expect(text(fixture)).toContain('channels.editor.shoutrrr.service');
      expect(text(fixture)).not.toContain('telegram://***@telegram?chats=@ops');
    });

    it('locks the kind of an existing channel and offers no replacement to viewers', () => {
      const { fixture, page } = mount({ channel: WEBHOOK, canAdmin: false });

      expect(page['kindControl'].disabled).toBe(true);
      expect(page['form'].disabled).toBe(true);
      expect(button(fixture, 'channels.editor.shoutrrr.replace')).toBeUndefined();
    });

    it('shows the server text of a rejected save', () => {
      const create = vi.fn(() =>
        throwError(
          () =>
            new HttpErrorResponse({
              status: 409,
              error: { type: 'about:blank', title: 'Conflict', status: 409, detail: 'name taken' },
            }),
        ),
      );
      const { fixture, page } = mount({ create });
      page['form'].controls.name.setValue('Ops');
      page['shoutrrrChoice'].setValue('expert');
      page['expertUrl'].setValue('ntfy://ntfy.sh/t');
      button(fixture, 'common.save')?.click();
      fixture.detectChanges();

      expect(fixture.nativeElement.querySelector('.error')).not.toBeNull();
      expect(page['saving']()).toBe(false);
    });

    it('shows a field error of the server at the name field', () => {
      const create = vi.fn(() =>
        throwError(
          () =>
            new HttpErrorResponse({
              status: 422,
              error: {
                type: 'about:blank',
                title: 'Validation Failed',
                status: 422,
                errors: [{ field: '/name', message: 'name is reserved' }],
              },
            }),
        ),
      );
      const { fixture, page } = mount({ create });
      page['form'].controls.name.setValue('Ops');
      page['shoutrrrChoice'].setValue('expert');
      page['expertUrl'].setValue('ntfy://ntfy.sh/t');
      button(fixture, 'common.save')?.click();
      fixture.detectChanges();

      expect(text(fixture)).toContain('name is reserved');
    });

    it('hides the event choice for system channels', () => {
      const { fixture } = mount({ scope: 'system' });

      expect(text(fixture)).toContain('channels.system.eventsHint');
      expect(text(fixture)).not.toContain('channels.editor.events');
    });

    describe('template secrets (${{Name}}, ADR 0049)', () => {
      const WITH_SECRET: NotificationChannel = {
        ...WEBHOOK,
        webhook: {
          ...WEBHOOK.webhook!,
          bodyTemplate: '{"token":"${{Token}}"}',
          templateSecrets: { Token: '***' },
        },
      };

      it('keeps a stored template secret and sends its mask when the placeholder stays', () => {
        const { fixture, api } = mount({ channel: WITH_SECRET });
        expect(text(fixture)).toContain('secretPlaceholders.stored');

        fixture.debugElement.componentInstance['submit']();
        expect(api.update).toHaveBeenCalledOnce();
        expect(lastInput(api.update).webhook?.templateSecrets).toEqual({ Token: '***' });
      });

      it('sends a typed secret for a name of the body template', () => {
        const { fixture, api, page } = mount({ channel: WEBHOOK });
        page['form'].controls.webhook.controls.bodyTemplate.setValue('{"a":"${{Api}}"}');
        fixture.detectChanges();
        const row = page['form'].controls.webhook.controls.templateSecrets.controls[0];
        row?.get('value')?.setValue('abc');

        page['submit']();
        expect(api.update).toHaveBeenCalledOnce();
        expect(lastInput(api.update).webhook?.templateSecrets).toEqual({ Api: 'abc' });
      });

      it('refuses to save while a name of the body template has no secret', () => {
        const { fixture, api, page } = mount({ channel: WEBHOOK });
        page['form'].controls.webhook.controls.bodyTemplate.setValue('{"a":"${{Api}}"}');
        fixture.detectChanges();

        page['submit']();
        fixture.detectChanges();
        expect(api.update).not.toHaveBeenCalled();
        expect(text(fixture)).toContain('secretPlaceholders.errors.missing');
      });

      it('leaves a dotless variable out of the payload when it has no secret', () => {
        const { api, page } = mount({ channel: WEBHOOK });
        page['form'].controls.webhook.controls.bodyTemplate.setValue('{"e":"${{event}}"}');

        page['submit']();
        expect(api.update).toHaveBeenCalledOnce();
        expect(lastInput(api.update).webhook?.templateSecrets).toBeUndefined();
      });

      it('sends no template secrets when the body template has no placeholder', () => {
        const { api, page } = mount({ channel: WEBHOOK });
        page['form'].controls.webhook.controls.bodyTemplate.setValue('{"plain":true}');

        page['submit']();
        expect(lastInput(api.update).webhook?.templateSecrets).toBeUndefined();
        expect(lastInput(api.update).webhook?.bodyTemplate).toBe('{"plain":true}');
      });

      it('shows the server error of the template secrets at the list', () => {
        const update = vi.fn(() =>
          throwError(
            () =>
              new HttpErrorResponse({
                status: 422,
                error: {
                  type: 'about:blank',
                  title: 'Validation Failed',
                  status: 422,
                  errors: [
                    { field: '/webhook/templateSecrets', message: 'secret Token is unknown' },
                  ],
                },
              }),
          ),
        );
        const { fixture, page } = mount({ channel: WITH_SECRET, update });
        page['submit']();
        fixture.detectChanges();
        expect(text(fixture)).toContain('secret Token is unknown');
      });
    });
  });
});
