// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { WritableSignal, signal } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { MatDialog } from '@angular/material/dialog';
import { ActivatedRoute, Router, convertToParamMap, provideRouter } from '@angular/router';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { provideEchartsCore } from 'ngx-echarts';
import { NEVER, Observable, Subject, of, throwError } from 'rxjs';
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { IncidentsService } from '../../api/gen/endpoints/incidents/incidents.service';
import { MonitorsService } from '../../api/gen/endpoints/monitors/monitors.service';
import {
  CheckResult,
  ErrorClass,
  Heartbeat,
  Incident,
  Monitor,
  StreamEvent,
  UptimeStats,
} from '../../api/gen/model';
import { AuthService } from '../../core/auth/auth.service';
import { ConfigService } from '../../core/config/config.service';
import { LiveStreamService } from '../../core/stream/live-stream.service';
import { MonitorDetailPage } from './monitor-detail-page';

const MONITOR: Monitor = {
  id: 'm1',
  name: 'Website',
  type: 'http',
  config: { url: 'https://example.com' },
  intervalSeconds: 60,
  status: 'UP',
  statusSince: new Date(Date.now() - 3600_000).toISOString(),
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
};

const UPTIME: UptimeStats = {
  range: '24h',
  uptimePercent: 99.5,
  upSeconds: 86_000,
  downSeconds: 400,
  maintenanceSeconds: 0,
  unknownSeconds: 0,
  latencyAvgMs: 42,
  latencyP95Ms: 90,
  buckets: [],
};

const SSRF_HINT =
  'The target address is in a blocked network range (private, loopback, link-local or cloud metadata). SSRF protection is on for this installation.';

const CHECK: CheckResult = {
  status: 'DOWN',
  latencyMs: 12,
  nodeId: 'node-1',
  checkedAt: '2026-01-01T10:00:00Z',
  errorClass: 'timeout',
  message: 'no answer',
};

type Mock = ReturnType<typeof vi.fn>;

/**
 * Stand-in for the chart library: jsdom has no canvas, so the latency chart is not
 * drawn. The tests check the page around the chart, not the drawing.
 */
const FAKE_ECHARTS = {
  use: (): void => undefined,
  init: () => new Proxy({}, { get: () => () => undefined }),
};

interface Setup {
  monitor?: () => Observable<Monitor>;
  canEdit?: boolean;
  heartbeats?: Heartbeat[];
  heartbeatsFail?: boolean;
  uptime?: () => Observable<UptimeStats>;
  incidents?: Incident[];
  incidentsFail?: boolean;
  check?: () => Observable<CheckResult>;
  /** Answer of the confirmation dialog for deleting the monitor. */
  confirmDelete?: boolean;
  pause?: () => Observable<Monitor>;
}

interface Harness {
  fixture: ComponentFixture<MonitorDetailPage>;
  monitors: Record<string, Mock>;
  incidents: Record<string, Mock>;
  events: Subject<StreamEvent>;
  resync: WritableSignal<number>;
  dialog: { open: Mock };
  router: Router;
}

function setup(options: Setup = {}): Harness {
  const heartbeats = options.heartbeats ?? [];
  const monitors = {
    getMonitor: vi.fn(options.monitor ?? (() => of(MONITOR))),
    listHeartbeats: vi.fn(() =>
      options.heartbeatsFail
        ? throwError(() => new HttpErrorResponse({ status: 500 }))
        : of({ items: heartbeats }),
    ),
    getUptime: vi.fn(options.uptime ?? (() => of(UPTIME))),
    getMonitorPush: vi.fn(() => of({ hasToken: false })),
    pauseMonitor: vi.fn(options.pause ?? (() => of({ ...MONITOR, status: 'PAUSED' as const }))),
    resumeMonitor: vi.fn(() => of({ ...MONITOR, status: 'UP' as const })),
    cloneMonitor: vi.fn(() => of({ ...MONITOR, id: 'm2' })),
    deleteMonitor: vi.fn(() => of(undefined)),
    testMonitor: vi.fn(options.check ?? (() => of(CHECK))),
  };
  const incidents = {
    listIncidents: vi.fn(() =>
      options.incidentsFail
        ? throwError(() => new HttpErrorResponse({ status: 500 }))
        : of({ items: options.incidents ?? [] }),
    ),
  };
  const events = new Subject<StreamEvent>();
  const resync = signal(0);
  const dialog = { open: vi.fn(() => ({ afterClosed: () => of(options.confirmDelete ?? false) })) };
  const live = { events: events.asObservable(), resync: resync.asReadonly() };

  TestBed.configureTestingModule({
    imports: [
      MonitorDetailPage,
      TranslocoTestingModule.forRoot({
        langs: {
          en: {
            monitorDetail: {
              errors: { notFound: 'Monitor not found' },
              errorHints: { ssrfBlocked: SSRF_HINT },
            },
          },
        },
        translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
      }),
    ],
    providers: [
      provideRouter([]),
      provideEchartsCore({ echarts: () => Promise.resolve(FAKE_ECHARTS) }),
      {
        provide: ActivatedRoute,
        useValue: { paramMap: of(convertToParamMap({ id: 'm1' })), parent: null },
      },
      { provide: MonitorsService, useValue: monitors },
      { provide: IncidentsService, useValue: incidents },
      { provide: LiveStreamService, useValue: live },
      {
        provide: AuthService,
        useValue: { canEdit: signal(options.canEdit ?? false).asReadonly() },
      },
      { provide: ConfigService, useValue: { apiBaseUrl: () => '' } },
      { provide: MatDialog, useValue: dialog },
    ],
  });
  const router = TestBed.inject(Router);
  const fixture = TestBed.createComponent(MonitorDetailPage);
  fixture.detectChanges();
  return { fixture, monitors, incidents, events, resync, dialog, router };
}

async function settle(fixture: ComponentFixture<MonitorDetailPage>): Promise<string> {
  for (let i = 0; i < 5; i++) {
    await fixture.whenStable();
    fixture.detectChanges();
  }
  return text(fixture);
}

function el(fixture: ComponentFixture<MonitorDetailPage>): HTMLElement {
  return fixture.nativeElement as HTMLElement;
}

function text(fixture: ComponentFixture<MonitorDetailPage>): string {
  return el(fixture).textContent ?? '';
}

/** The button whose text contains this label. */
function button(fixture: ComponentFixture<MonitorDetailPage>, label: string): HTMLButtonElement {
  const found = [...el(fixture).querySelectorAll('button')].find((b) =>
    b.textContent.includes(label),
  );
  if (!found) {
    throw new Error(`no button with text ${label}`);
  }
  return found;
}

function heartbeat(errorClass: ErrorClass, nodeId = 'node-1'): Heartbeat {
  return {
    nodeId,
    ts: new Date(Date.now() - 60_000).toISOString(),
    status: 'DOWN',
    latencyMs: 0,
    errorClass,
    message: 'check failed',
  };
}

function incident(id: string, resolvedAt: string | null, cause: string): Incident {
  return {
    id,
    monitorId: 'm1',
    monitorName: 'Website',
    startedAt: new Date(Date.now() - 7_200_000).toISOString(),
    resolvedAt,
    cause,
  };
}

describe('MonitorDetailPage', () => {
  beforeAll(() => {
    // The latency chart observes its size; the test DOM has no ResizeObserver.
    if (!('ResizeObserver' in globalThis)) {
      globalThis.ResizeObserver = class {
        observe(): void {}
        unobserve(): void {}
        disconnect(): void {}
      } as unknown as typeof ResizeObserver;
    }
  });

  beforeEach(() => {
    TestBed.resetTestingModule();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  describe('header and facts', () => {
    it('shows the monitor name, its target and the edit actions for editors', async () => {
      const { fixture } = setup({ canEdit: true });
      const content = await settle(fixture);

      expect(content).toContain('Website');
      expect(content).toContain('https://example.com');
      expect(el(fixture).querySelector('a[href="/monitors/m1/edit"]')).not.toBeNull();
    });

    it('hides the edit actions for viewers', async () => {
      const { fixture } = setup({ canEdit: false });
      await settle(fixture);

      expect(el(fixture).querySelector('a[href="/monitors/m1/edit"]')).toBeNull();
      expect(el(fixture).querySelectorAll('button').length).toBeLessThan(5);
    });

    it('shows the push section only for push monitors', async () => {
      const plain = setup();
      await settle(plain.fixture);
      expect(el(plain.fixture).querySelector('app-push-section')).toBeNull();
      plain.fixture.destroy();
      TestBed.resetTestingModule();

      const push = setup({
        monitor: () =>
          of({ ...MONITOR, type: 'push', config: { periodSeconds: 3600, graceSeconds: 300 } }),
      });
      const content = await settle(push.fixture);

      expect(el(push.fixture).querySelector('app-push-section')).not.toBeNull();
      expect(content).toContain('monitorDetail.push.title');
      expect(content).toContain('monitorDetail.push.target');
    });

    it('shows the not-found message without a retry when the monitor does not exist', async () => {
      const { fixture } = setup({
        monitor: () => throwError(() => new HttpErrorResponse({ status: 404 })),
      });
      const content = await settle(fixture);

      expect(content).toContain('Monitor not found');
      expect(
        [...el(fixture).querySelectorAll('button')].some((b) =>
          b.textContent.includes('common.retry'),
        ),
      ).toBe(false);
    });

    it('shows the load error with a retry for other failures, and reloads the monitor', async () => {
      const { fixture, monitors } = setup({
        monitor: () => throwError(() => new HttpErrorResponse({ status: 500 })),
      });
      const content = await settle(fixture);
      expect(content).toContain('monitorDetail.errors.load');

      button(fixture, 'common.retry').click();
      await settle(fixture);
      expect(monitors['getMonitor']).toHaveBeenCalledTimes(2);
    });

    it('shows the loading text while the monitor is requested', async () => {
      const { fixture } = setup({ monitor: () => NEVER });
      fixture.detectChanges();
      const content = text(fixture);

      expect(content).toContain('common.loading');
      expect(content).not.toContain('Website');
    });

    it('shows the flapping badge only for flapping monitors', async () => {
      const { fixture } = setup({ monitor: () => of({ ...MONITOR, flapping: true }) });
      await settle(fixture);

      expect(el(fixture).querySelector('app-flapping-badge')).not.toBeNull();
    });
  });

  describe('monitor actions', () => {
    it('pauses an active monitor and shows it as paused afterwards', async () => {
      const { fixture, monitors } = setup({ canEdit: true });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.pause').click();
      const content = await settle(fixture);

      expect(monitors['pauseMonitor']).toHaveBeenCalledWith('m1');
      expect(content).toContain('monitorDetail.actions.resume');
    });

    it('resumes a paused monitor', async () => {
      const { fixture, monitors } = setup({
        canEdit: true,
        monitor: () => of({ ...MONITOR, status: 'PAUSED' }),
      });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.resume').click();
      await settle(fixture);

      expect(monitors['resumeMonitor']).toHaveBeenCalledWith('m1');
    });

    it('clones the monitor and opens the copy', async () => {
      const { fixture, monitors, router } = setup({ canEdit: true });
      const navigate = vi.spyOn(router, 'navigate').mockResolvedValue(true);
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.clone').click();
      await settle(fixture);

      expect(monitors['cloneMonitor']).toHaveBeenCalledWith('m1');
      expect(navigate).toHaveBeenCalledWith(['/monitors', 'm2']);
    });

    it('shows the action error when an action fails', async () => {
      const { fixture } = setup({
        canEdit: true,
        pause: () => throwError(() => new HttpErrorResponse({ status: 500 })),
      });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.pause').click();
      const content = await settle(fixture);

      expect(content).toContain('monitorDetail.errors.action');
    });

    it('disables the action buttons while an action is running', async () => {
      const { fixture } = setup({ canEdit: true, pause: () => NEVER });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.pause').click();
      fixture.detectChanges();

      expect(button(fixture, 'monitorDetail.actions.clone').disabled).toBe(true);
      expect(button(fixture, 'monitorDetail.actions.delete').disabled).toBe(true);
    });

    it('deletes the monitor after confirmation and returns to the overview', async () => {
      const { fixture, monitors, dialog, router } = setup({ canEdit: true, confirmDelete: true });
      const navigateByUrl = vi.spyOn(router, 'navigateByUrl').mockResolvedValue(true);
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.delete').click();
      await settle(fixture);

      expect(dialog.open).toHaveBeenCalled();
      expect(monitors['deleteMonitor']).toHaveBeenCalledWith('m1');
      expect(navigateByUrl).toHaveBeenCalledWith('/');
    });

    it('keeps the monitor when the deletion is not confirmed', async () => {
      const { fixture, monitors } = setup({ canEdit: true, confirmDelete: false });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.delete').click();
      await settle(fixture);

      expect(monitors['deleteMonitor']).not.toHaveBeenCalled();
    });

    it('shows the action error when the deletion fails', async () => {
      const { fixture, monitors } = setup({ canEdit: true, confirmDelete: true });
      monitors['deleteMonitor'].mockReturnValueOnce(
        throwError(() => new HttpErrorResponse({ status: 500 })),
      );
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.delete').click();
      const content = await settle(fixture);

      expect(content).toContain('monitorDetail.errors.action');
    });
  });

  describe('test check', () => {
    it('runs a check and shows its result with the SSRF hint, until closed', async () => {
      const { fixture, monitors } = setup({
        canEdit: true,
        check: () => of({ ...CHECK, errorClass: 'ssrf_blocked', message: undefined }),
      });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.test').click();
      const content = await settle(fixture);

      expect(monitors['testMonitor']).toHaveBeenCalledWith('m1');
      expect(content).toContain('monitorDetail.test.title');
      expect(content).toContain('node-1');
      expect(content).toContain('12 ms');
      expect(content).toContain(SSRF_HINT);

      button(fixture, 'common.close').click();
      fixture.detectChanges();
      expect(text(fixture)).not.toContain('monitorDetail.test.title');
    });

    it('shows the error class and message of a failed check result', async () => {
      const { fixture } = setup({ canEdit: true });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.test').click();
      const content = await settle(fixture);

      expect(content).toContain('timeout');
      expect(content).toContain('no answer');
      expect(content).not.toContain(SSRF_HINT);
    });

    it('shows the running text while the check is in progress', async () => {
      const { fixture } = setup({ canEdit: true, check: () => NEVER });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.test').click();
      const content = await settle(fixture);

      expect(content).toContain('monitorDetail.test.running');
      expect(button(fixture, 'monitorDetail.actions.test').disabled).toBe(true);
    });

    it('shows the failure text when the check cannot run', async () => {
      const { fixture } = setup({
        canEdit: true,
        check: () => throwError(() => new HttpErrorResponse({ status: 503 })),
      });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.test').click();
      const content = await settle(fixture);

      expect(content).toContain('monitorDetail.test.failed');
    });

    it('shows the client certificate facts of a check that sent one', async () => {
      const { fixture } = setup({
        canEdit: true,
        check: () =>
          of({
            ...CHECK,
            details: {
              clientCertSubject: 'CN=probe-client',
              clientCertIssuer: 'CN=Pulse CA',
              clientCertNotAfter: '2030-01-01T00:00:00Z',
              clientCertSent: true,
            },
          }),
      });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.test').click();
      const content = await settle(fixture);

      expect(content).toContain('CN=probe-client');
      expect(content).toContain('CN=Pulse CA');
      expect(content).toContain('monitorDetail.test.clientCert.notAfter');
      expect(content).toContain('common.yes');
    });

    it('says no when the check sent no client certificate and the issuer is unknown', async () => {
      const { fixture } = setup({
        canEdit: true,
        check: () =>
          of({
            ...CHECK,
            details: { clientCertSubject: 'CN=probe-client', clientCertNotAfter: 'not a date' },
          }),
      });
      await settle(fixture);

      button(fixture, 'monitorDetail.actions.test').click();
      const content = await settle(fixture);

      expect(content).not.toContain('monitorDetail.test.clientCert.issuer');
      expect(content).toContain('common.no');
    });
  });

  describe('uptime and range', () => {
    it('shows the uptime figures with formatted numbers', async () => {
      const { fixture } = setup();
      const content = await settle(fixture);

      expect(content).toContain('99.5 %');
      expect(content).toContain('42 ms');
      expect(content).toContain('90 ms');
    });

    it('loads the uptime of the chosen range and explains the buckets for longer ranges', async () => {
      const { fixture, monitors } = setup();
      await settle(fixture);

      button(fixture, 'monitorDetail.range.7d').click();
      const content = await settle(fixture);

      expect(JSON.stringify(monitors['getUptime'].mock.lastCall)).toContain('7d');
      expect(content).toContain('monitorDetail.chart.bucketNote');
    });

    it('shows the uptime error with a retry that loads the uptime again', async () => {
      const { fixture, monitors } = setup({
        uptime: () => throwError(() => new HttpErrorResponse({ status: 500 })),
      });
      const content = await settle(fixture);
      expect(content).toContain('monitorDetail.errors.section');

      button(fixture, 'common.retry').click();
      await settle(fixture);
      expect(monitors['getUptime']).toHaveBeenCalledTimes(2);
    });

    it('filters the uptime by node when a node is chosen', async () => {
      const { fixture, monitors } = setup({
        heartbeats: [heartbeat('timeout', 'node-1'), heartbeat('timeout', 'node-2')],
      });
      await settle(fixture);
      const component = fixture.componentInstance as unknown as {
        nodeFilter: WritableSignal<string | null>;
      };

      component.nodeFilter.set('node-2');
      await settle(fixture);

      expect(JSON.stringify(monitors['getUptime'].mock.lastCall)).toContain('node-2');
    });

    it('shows the chart empty text when there is no latency data', async () => {
      const { fixture } = setup({ heartbeats: [] });
      const content = await settle(fixture);

      expect(content).toContain('monitorDetail.chart.noData');
    });
  });

  describe('nodes table', () => {
    it('lists the latest result of each node', async () => {
      const { fixture } = setup({
        heartbeats: [heartbeat('timeout', 'node-1'), heartbeat('ssrf_blocked', 'node-2')],
      });
      const content = await settle(fixture);

      expect(content).toContain('node-1');
      expect(content).toContain('node-2');
      expect(content).toContain('ssrf_blocked');
      expect(content).toContain(SSRF_HINT);
    });

    it('shows the empty text when no node has reported', async () => {
      const { fixture } = setup({ heartbeats: [] });
      const content = await settle(fixture);

      expect(content).toContain('monitorDetail.nodes.empty');
    });

    it('shows the section error with a retry when the heartbeats cannot be loaded', async () => {
      const { fixture, monitors } = setup({ heartbeatsFail: true });
      const content = await settle(fixture);
      expect(content).toContain('monitorDetail.errors.section');

      const retry = [...el(fixture).querySelectorAll('button')].filter((b) =>
        b.textContent.includes('common.retry'),
      );
      expect(retry.length).toBeGreaterThan(0);
      retry[0]?.click();
      await settle(fixture);
      expect(monitors['listHeartbeats']).toHaveBeenCalledTimes(2);
    });
  });

  describe('incidents', () => {
    it('lists resolved and ongoing incidents with their causes', async () => {
      const { fixture } = setup({
        incidents: [
          incident('i1', new Date().toISOString(), 'connection refused'),
          incident('i2', null, 'deadline exceeded'),
        ],
      });
      const content = await settle(fixture);

      expect(content).toContain('connection refused');
      expect(content).toContain('deadline exceeded');
      expect(content).toContain('monitorDetail.incidents.resolved');
      expect(content).toContain('monitorDetail.incidents.ongoing');
    });

    it('shows the empty text when there are no incidents', async () => {
      const { fixture } = setup({ incidents: [] });
      const content = await settle(fixture);

      expect(content).toContain('monitorDetail.incidents.empty');
    });

    it('shows the section error with a retry when incidents cannot be loaded', async () => {
      const { fixture, incidents } = setup({ incidentsFail: true });
      const content = await settle(fixture);
      expect(content).toContain('monitorDetail.errors.section');

      const retry = [...el(fixture).querySelectorAll('button')].filter((b) =>
        b.textContent.includes('common.retry'),
      );
      retry[0]?.click();
      await settle(fixture);
      expect(incidents['listIncidents']).toHaveBeenCalledTimes(2);
    });
  });

  describe('live updates', () => {
    it('appends a live heartbeat of this monitor to the nodes table', async () => {
      const { fixture, events } = setup({ heartbeats: [heartbeat('timeout', 'node-1')] });
      await settle(fixture);

      events.next({
        type: 'heartbeat',
        ts: new Date().toISOString(),
        monitorId: 'm1',
        heartbeat: heartbeat(undefined as unknown as ErrorClass, 'node-9'),
      } as StreamEvent);
      const content = await settle(fixture);

      expect(content).toContain('node-9');
    });

    it('reloads the monitor and its push state on a state event', async () => {
      const { fixture, monitors, events } = setup();
      await settle(fixture);
      const before = monitors['getMonitor'].mock.calls.length;

      events.next({ type: 'state', ts: new Date().toISOString(), monitorId: 'm1' } as StreamEvent);
      await settle(fixture);

      expect(monitors['getMonitor'].mock.calls.length).toBeGreaterThan(before);
    });

    it('reloads the incidents on an incident event', async () => {
      const { fixture, incidents, events } = setup();
      await settle(fixture);

      events.next({
        type: 'incident',
        ts: new Date().toISOString(),
        monitorId: 'm1',
      } as StreamEvent);
      await settle(fixture);

      expect(incidents['listIncidents']).toHaveBeenCalledTimes(2);
    });

    it('ignores events of other monitors and of unknown types', async () => {
      const { fixture, monitors, incidents, events } = setup({
        heartbeats: [heartbeat('timeout', 'node-1')],
      });
      await settle(fixture);
      const calls = monitors['getMonitor'].mock.calls.length;

      events.next({
        type: 'state',
        ts: new Date().toISOString(),
        monitorId: 'other',
      } as StreamEvent);
      events.next({ type: 'node', ts: new Date().toISOString(), monitorId: 'm1' } as StreamEvent);
      await settle(fixture);

      expect(monitors['getMonitor'].mock.calls.length).toBe(calls);
      expect(incidents['listIncidents']).toHaveBeenCalledTimes(1);
    });

    it('reloads everything after a reconnect of the live stream', async () => {
      const { fixture, monitors, incidents, resync } = setup();
      await settle(fixture);
      const calls = monitors['getMonitor'].mock.calls.length;

      resync.set(1);
      TestBed.flushEffects();
      await settle(fixture);

      expect(monitors['getMonitor'].mock.calls.length).toBeGreaterThan(calls);
      expect(incidents['listIncidents']).toHaveBeenCalledTimes(2);
    });
  });
});
