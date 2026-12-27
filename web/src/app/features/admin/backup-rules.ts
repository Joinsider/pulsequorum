// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { BackupRequest, Problem } from '../../api/gen/model';
import { problemOf } from '../../shared/problem';

/** Limits of `BackupRequest.recipients` in api/openapi.yaml. */
export const MAX_RECIPIENTS = 16;

/**
 * Shapes of an age public key (lowercase bech32; the alphabet has no 1, b, i or o):
 * a classic X25519 key is `age1` plus 58 characters (62 in total), a hybrid
 * post-quantum key is `age1pq1` plus 1952 characters (1959 in total).
 */
const AGE_CLASSIC_KEY = /^age1[02-9ac-hj-np-z]{58}$/;
const AGE_HYBRID_KEY = /^age1pq1[02-9ac-hj-np-z]{1952}$/;

/** Go durations offered for `metricsSince`; an empty value means all metrics. */
export const METRICS_PERIODS = [
  { value: '', key: 'admin.backup.metrics.all' },
  { value: '720h', key: 'admin.backup.metrics.d30' },
  { value: '2160h', key: 'admin.backup.metrics.d90' },
  { value: '8760h', key: 'admin.backup.metrics.d365' },
] as const;

/** A problem with the recipient list: a translation key and its parameters. */
export interface RecipientIssue {
  readonly key: string;
  readonly params?: Readonly<Record<string, number>>;
}

/** The non-empty, trimmed lines of the recipient text, one key per line. */
export function parseRecipients(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line !== '');
}

/**
 * Checks the recipient text. Returns null when it is usable. Line numbers in
 * the message count the lines of the text, blank lines included. Classic and
 * hybrid keys are both valid, but the age library refuses to mix them in one
 * backup, so a list holding both kinds is reported as mixed.
 */
export function recipientIssue(text: string): RecipientIssue | null {
  const keys = parseRecipients(text);
  if (keys.length === 0) {
    return { key: 'admin.backup.recipients.required' };
  }
  if (keys.length > MAX_RECIPIENTS) {
    return { key: 'admin.backup.recipients.tooMany', params: { max: MAX_RECIPIENTS } };
  }
  const lines = text.split(/\r?\n/);
  let hasClassic = false;
  let hasHybrid = false;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].trim();
    if (line === '') {
      continue;
    }
    if (AGE_HYBRID_KEY.test(line)) {
      hasHybrid = true;
    } else if (AGE_CLASSIC_KEY.test(line)) {
      hasClassic = true;
    } else {
      return { key: 'admin.backup.recipients.invalid', params: { line: i + 1 } };
    }
  }
  if (hasClassic && hasHybrid) {
    return { key: 'admin.backup.recipients.mixed' };
  }
  return null;
}

/**
 * Request body of `createBackup`. `metricsSince` is sent only together with
 * `includeMetrics`, and only when a period was chosen.
 */
export function buildBackupRequest(
  recipients: readonly string[],
  includeMetrics: boolean,
  metricsSince: string,
): BackupRequest {
  if (!includeMetrics) {
    return { recipients: [...recipients], includeMetrics: false };
  }
  const period = metricsSince.trim();
  return period === ''
    ? { recipients: [...recipients], includeMetrics: true }
    : { recipients: [...recipients], includeMetrics: true, metricsSince: period };
}

/**
 * File name of the download: the `filename` of Content-Disposition, reduced to
 * its base name, else `pulsequorum-<backup id>.ucbak`.
 */
export function backupFileName(disposition: string | null, backupId: string | null): string {
  const fromHeader = disposition ? filenameOf(disposition) : null;
  if (fromHeader) {
    return fromHeader;
  }
  return backupId ? `pulsequorum-${backupId}.ucbak` : 'pulsequorum-backup.ucbak';
}

/** The `filename` parameter (plain or RFC 5987 encoded), without any path part. */
function filenameOf(disposition: string): string | null {
  const star = /filename\*\s*=\s*(?:UTF-8'')?([^;]+)/i.exec(disposition);
  const plain = /filename\s*=\s*"?([^";]+)"?/i.exec(disposition);
  let raw = star?.[1] ?? plain?.[1] ?? null;
  if (raw === null) {
    return null;
  }
  try {
    raw = decodeURIComponent(raw.trim().replace(/^"|"$/g, ''));
  } catch {
    raw = raw.trim().replace(/^"|"$/g, '');
  }
  const base = raw.split(/[\\/]/).pop()?.trim() ?? '';
  return base === '' || base === '.' || base === '..' ? null : base;
}

/** Translation key of a failed export call. */
export function backupErrorKey(status: number | undefined): string {
  switch (status) {
    case 403:
      return 'admin.error.forbidden';
    case 422:
      return 'admin.backup.error.invalid';
    case 429:
      return 'admin.backup.error.busy';
    case 503:
      return 'admin.backup.error.unavailable';
    default:
      return 'admin.error.generic';
  }
}

/**
 * Problem details of a failed export. The call asks for a blob, so the RFC 9457
 * body arrives as a Blob that `problemOf` cannot read; this parses it first.
 */
export async function backupProblemOf(err: unknown): Promise<Problem | null> {
  if (!(err instanceof HttpErrorResponse)) {
    return null;
  }
  if (err.error instanceof Blob) {
    const text = await readBlobText(err.error);
    if (text === null) {
      return null;
    }
    try {
      const body: unknown = JSON.parse(text);
      return problemOf(new HttpErrorResponse({ status: err.status, error: body }));
    } catch {
      return null;
    }
  }
  return problemOf(err);
}

/** Text of a blob, or null if it cannot be read. FileReader works in every browser the SPA supports. */
export function readBlobText(blob: Blob): Promise<string | null> {
  return new Promise((resolve) => {
    const reader = new FileReader();
    reader.onload = () => resolve(typeof reader.result === 'string' ? reader.result : null);
    reader.onerror = () => resolve(null);
    reader.readAsText(blob);
  });
}

/**
 * Starts a browser download of `blob` under `filename`. The object URL is
 * released after a short delay, because some browsers still need it while the
 * download starts.
 */
export function downloadBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  link.rel = 'noopener';
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1_000);
}
