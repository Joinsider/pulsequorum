// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { signal } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { Subject, of, throwError } from 'rxjs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { StreamService as StreamApi } from '../../api/gen/endpoints/stream/stream.service';
import { StreamEvent } from '../../api/gen/model';
import { AuthService } from '../auth/auth.service';
import { NodeSelector } from '../failover/node-selector.service';
import { LiveStreamService, parseEvent, streamUrlFor } from './live-stream.service';

describe('parseEvent', () => {
  it('accepts well-formed events', () => {
    const e = parseEvent(
      '{"type":"state","ts":"2026-10-21T10:00:00Z","monitorId":"m1","status":"DOWN"}',
    );
    expect(e?.type).toBe('state');
    expect(e?.status).toBe('DOWN');
  });

  it.each([
    ['not json'],
    ['null'],
    ['"state"'],
    ['{"type":"other","ts":"x"}'],
    ['{"type":"state"}'],
    [new ArrayBuffer(4)],
  ])('drops %s', (data) => {
    expect(parseEvent(data)).toBeNull();
  });
});

describe('streamUrlFor', () => {
  it.each([
    ['https://n1.example', 'wss://n1.example/api/v1/stream?ticket=t1'],
    ['https://n2.example:8443', 'wss://n2.example:8443/api/v1/stream?ticket=t1'],
    ['http://localhost:8080', 'ws://localhost:8080/api/v1/stream?ticket=t1'],
  ])('pins the socket to %s', (origin, expected) => {
    expect(streamUrlFor(origin, 't1')).toBe(expected);
  });

  it('uses the page origin in same-origin mode', () => {
    expect(streamUrlFor('', 't1')).toBe(
      window.location.origin.replace(/^http/, 'ws') + '/api/v1/stream?ticket=t1',
    );
  });
});

/** Test double of the browser WebSocket: the test drives open, messages and close by hand. */
class FakeSocket {
  static readonly OPEN = 1;
  static instances: FakeSocket[] = [];

  readyState = 0;
  sent: string[] = [];
  closedWith: { code?: number; reason?: string } | null = null;
  onopen: (() => void) | null = null;
  onmessage: ((msg: { data: unknown }) => void) | null = null;
  onerror: (() => void) | null = null;
  onclose: ((ev: { code: number }) => void) | null = null;

  constructor(readonly url: string) {
    FakeSocket.instances.push(this);
  }

  send(data: string): void {
    this.sent.push(data);
  }

  close(code?: number, reason?: string): void {
    this.closedWith = { code, reason };
    this.readyState = 3;
  }

  open(): void {
    this.readyState = FakeSocket.OPEN;
    this.onopen?.();
  }

  receive(data: unknown): void {
    this.onmessage?.({ data });
  }

  fail(code: number): void {
    this.readyState = 3;
    this.onclose?.({ code });
  }
}

const STATE_EVENT = '{"type":"state","ts":"2026-10-21T10:00:00Z","monitorId":"m1","status":"UP"}';

describe('LiveStreamService', () => {
  let ticket: ReturnType<typeof vi.fn>;
  let authenticated: ReturnType<typeof signal<boolean>>;
  let current: ReturnType<typeof signal<string>>;
  let sessionExpired: ReturnType<typeof vi.fn>;
  let refresh: ReturnType<typeof vi.fn>;
  let reportFailure: ReturnType<typeof vi.fn>;
  let reportSuccess: ReturnType<typeof vi.fn>;

  function create(): LiveStreamService {
    TestBed.configureTestingModule({
      providers: [
        { provide: StreamApi, useValue: { createStreamTicket: ticket } },
        {
          provide: AuthService,
          useValue: { authenticated, sessionExpired, refresh },
        },
        {
          provide: NodeSelector,
          useValue: { current, reportFailure, reportSuccess },
        },
      ],
    });
    const service = TestBed.inject(LiveStreamService);
    TestBed.flushEffects();
    return service;
  }

  /** Lets the pending ticket promise and timers without delay run. */
  async function settle(ms = 0): Promise<void> {
    await vi.advanceTimersByTimeAsync(ms);
  }

  /** Runs the promise continuations of the service (ticket answers), not the timers. */
  async function flushMicrotasks(): Promise<void> {
    for (let i = 0; i < 10; i++) {
      await Promise.resolve();
    }
  }

  function lastSocket(): FakeSocket {
    const socket = FakeSocket.instances.at(-1);
    if (!socket) {
      throw new Error('no socket opened');
    }
    return socket;
  }

  beforeEach(() => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    vi.stubGlobal('WebSocket', FakeSocket);
    FakeSocket.instances = [];
    ticket = vi.fn(() => of({ ticket: 'tk' }));
    authenticated = signal(true);
    current = signal('https://n1.example');
    sessionExpired = vi.fn(async () => undefined);
    refresh = vi.fn(async () => true);
    reportFailure = vi.fn();
    reportSuccess = vi.fn();
  });

  afterEach(() => {
    TestBed.resetTestingModule();
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('requests a ticket from the chosen node and connects with it', async () => {
    const service = create();
    expect(service.state()).toBe('connecting');
    await settle();

    expect(ticket).toHaveBeenCalledTimes(1);
    expect(FakeSocket.instances).toHaveLength(1);
    expect(lastSocket().url).toBe('wss://n1.example/api/v1/stream?ticket=tk');
  });

  it('is open and reports the node as working once the socket opens', async () => {
    const service = create();
    await settle();
    lastSocket().open();

    expect(service.state()).toBe('open');
    expect(reportSuccess).toHaveBeenCalledWith('https://n1.example');
    expect(service.resync()).toBe(0);
  });

  it('stays idle and requests nothing while signed out', async () => {
    authenticated.set(false);
    const service = create();
    await settle();

    expect(service.state()).toBe('idle');
    expect(ticket).not.toHaveBeenCalled();
  });

  it('sends the monitor filter once open and not before', async () => {
    const service = create();
    service.setMonitorFilter(['m1']);
    await settle();
    expect(lastSocket().sent).toEqual([]);

    lastSocket().open();
    expect(lastSocket().sent).toEqual(['{"monitorIds":["m1"]}']);

    service.setMonitorFilter([]);
    expect(lastSocket().sent).toEqual(['{"monitorIds":["m1"]}', '{"monitorIds":[]}']);
  });

  it('emits well-formed events and drops malformed ones', async () => {
    const service = create();
    const received: StreamEvent[] = [];
    service.events.subscribe((e) => received.push(e));
    await settle();
    lastSocket().open();

    lastSocket().receive('not json');
    lastSocket().receive(STATE_EVENT);

    expect(received.map((e) => e.type)).toEqual(['state']);
    expect(received[0]?.monitorId).toBe('m1');
  });

  it('reports a failure of the node once per socket, even with an error and a close', async () => {
    create();
    await settle();
    lastSocket().onerror?.();
    lastSocket().fail(1006);

    expect(reportFailure).toHaveBeenCalledTimes(1);
    expect(reportFailure).toHaveBeenCalledWith('https://n1.example');
  });

  it('does not report failures of a same-origin connection without a pinned node', async () => {
    current.set('');
    const service = create();
    await settle();

    expect(lastSocket().url).toContain('/api/v1/stream?ticket=tk');
    lastSocket().open();
    expect(reportSuccess).not.toHaveBeenCalled();
    lastSocket().fail(1006);
    expect(reportFailure).not.toHaveBeenCalled();
    expect(service.state()).toBe('reconnecting');
  });

  it('reconnects after a lost connection and resynchronises once it is open again', async () => {
    const service = create();
    await settle();
    lastSocket().open();

    lastSocket().fail(1006);
    expect(service.state()).toBe('reconnecting');

    await settle(0);
    expect(FakeSocket.instances).toHaveLength(2);
    lastSocket().open();

    expect(service.state()).toBe('open');
    expect(service.resync()).toBe(1);
  });

  it('grows the retry delay with every failed attempt', async () => {
    vi.mocked(Math.random).mockReturnValue(0.99);
    ticket
      .mockReturnValueOnce(throwError(() => new Error('offline')))
      .mockReturnValueOnce(throwError(() => new Error('offline')));
    create();
    await settle();
    expect(ticket).toHaveBeenCalledTimes(1);

    // first retry: 0.99 * 1 s
    await settle(989);
    expect(ticket).toHaveBeenCalledTimes(1);
    await settle(1);
    expect(ticket).toHaveBeenCalledTimes(2);

    // the second failure doubles the cap: 0.99 * 2 s
    await settle(1979);
    expect(ticket).toHaveBeenCalledTimes(2);
    await settle(1);
    expect(ticket).toHaveBeenCalledTimes(3);
    expect(FakeSocket.instances).toHaveLength(1);
  });

  it('retries after a failed ticket request', async () => {
    ticket.mockReturnValueOnce(throwError(() => new Error('offline')));
    const service = create();
    await settle();

    // the retry delay is 0 here, so the second attempt already ran
    expect(ticket).toHaveBeenCalledTimes(2);
    expect(service.state()).toBe('reconnecting');
    expect(FakeSocket.instances).toHaveLength(1);
  });

  it('refreshes the session on a 4001 close and reconnects', async () => {
    create();
    await settle();
    lastSocket().open();

    lastSocket().fail(4001);
    await settle();

    expect(refresh).toHaveBeenCalledTimes(1);
    expect(sessionExpired).not.toHaveBeenCalled();
    expect(FakeSocket.instances).toHaveLength(2);
  });

  it('ends the session when the token cannot be refreshed after a 4001 close', async () => {
    refresh.mockResolvedValueOnce(false);
    create();
    await settle();
    lastSocket().open();

    lastSocket().fail(4001);
    await settle(60_000);

    expect(sessionExpired).toHaveBeenCalledTimes(1);
    expect(FakeSocket.instances).toHaveLength(1);
  });

  it('ends the session on a 4003 close without reporting the node or reconnecting', async () => {
    create();
    await settle();
    lastSocket().open();

    lastSocket().fail(4003);
    await settle(60_000);

    expect(sessionExpired).toHaveBeenCalledTimes(1);
    expect(reportFailure).not.toHaveBeenCalled();
    expect(refresh).not.toHaveBeenCalled();
    expect(FakeSocket.instances).toHaveLength(1);
  });

  it('retries with the node chosen at the time, not the node of a ticket that went stale', async () => {
    const pending = new Subject<{ ticket: string }>();
    ticket.mockReturnValueOnce(pending);
    const service = create();
    current.set('https://n2.example');
    pending.next({ ticket: 'old' });
    pending.complete();
    await flushMicrotasks();

    expect(FakeSocket.instances).toHaveLength(0);
    expect(service.state()).toBe('reconnecting');

    await settle();
    expect(ticket).toHaveBeenCalledTimes(2);
    expect(lastSocket().url).toBe('wss://n2.example/api/v1/stream?ticket=tk');
  });

  it('ignores a ticket answer that arrives after sign-out', async () => {
    const pending = new Subject<{ ticket: string }>();
    ticket.mockReturnValueOnce(pending);
    create();
    authenticated.set(false);
    TestBed.flushEffects();
    pending.next({ ticket: 'late' });
    pending.complete();
    await settle(60_000);

    expect(FakeSocket.instances).toHaveLength(0);
  });

  it('closes the socket, cancels a pending retry and goes idle on sign-out', async () => {
    const service = create();
    await settle();
    lastSocket().fail(1006);
    expect(service.state()).toBe('reconnecting');

    authenticated.set(false);
    TestBed.flushEffects();
    await settle(60_000);

    expect(service.state()).toBe('idle');
    expect(FakeSocket.instances).toHaveLength(1);
  });

  it('closes an open socket with a normal close code on sign-out and drops its later events', async () => {
    const service = create();
    const received: StreamEvent[] = [];
    service.events.subscribe((e) => received.push(e));
    await settle();
    const socket = lastSocket();
    socket.open();

    authenticated.set(false);
    TestBed.flushEffects();
    socket.receive(STATE_EVENT);

    expect(socket.closedWith).toEqual({ code: 1000, reason: 'signed out' });
    expect(received).toEqual([]);
    expect(service.state()).toBe('idle');
  });

  it('ignores the close of a socket that belongs to a stopped session', async () => {
    create();
    await settle();
    const socket = lastSocket();
    socket.open();
    authenticated.set(false);
    TestBed.flushEffects();

    socket.fail(1006);

    expect(reportFailure).not.toHaveBeenCalled();
    expect(refresh).not.toHaveBeenCalled();
  });
});
