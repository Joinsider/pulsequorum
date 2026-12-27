// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { describe, expect, it } from 'vitest';
import {
  backupErrorKey,
  backupFileName,
  backupProblemOf,
  buildBackupRequest,
  MAX_RECIPIENTS,
  parseRecipients,
  readBlobText,
  recipientIssue,
} from './backup-rules';

/** A syntactically valid age public key (age1 plus 58 bech32 characters). */
const KEY_A = 'age1' + 'q'.repeat(58);
const KEY_B = 'age1' + 'p'.repeat(58);
/** A syntactically valid hybrid post-quantum public key (age1pq1 plus 1952 characters). */
const HYBRID_A = 'age1pq1' + 'q'.repeat(1952);
const HYBRID_B = 'age1pq1' + 'p'.repeat(1952);

describe('parseRecipients', () => {
  it('splits on line breaks, trims and drops blank lines', () => {
    expect(parseRecipients(`  ${KEY_A} \r\n\n${KEY_B}\n   \n`)).toEqual([KEY_A, KEY_B]);
  });

  it('returns nothing for blank text', () => {
    expect(parseRecipients(' \n\n')).toEqual([]);
  });
});

describe('recipientIssue', () => {
  it('accepts one or more age public keys', () => {
    expect(recipientIssue(`${KEY_A}\n${KEY_B}`)).toBeNull();
  });

  it('accepts a hybrid post-quantum key', () => {
    expect(recipientIssue(HYBRID_A)).toBeNull();
  });

  it('accepts two hybrid keys', () => {
    expect(recipientIssue(`${HYBRID_A}\n${HYBRID_B}`)).toBeNull();
  });

  it('rejects a hybrid key one character too short or too long', () => {
    const short = 'age1pq1' + 'q'.repeat(1951);
    const long = 'age1pq1' + 'q'.repeat(1953);
    expect(recipientIssue(short)).toEqual({
      key: 'admin.backup.recipients.invalid',
      params: { line: 1 },
    });
    expect(recipientIssue(long)).toEqual({
      key: 'admin.backup.recipients.invalid',
      params: { line: 1 },
    });
  });

  it('rejects classic and hybrid keys mixed in one list', () => {
    expect(recipientIssue(`${KEY_A}\n${HYBRID_A}`)).toEqual({
      key: 'admin.backup.recipients.mixed',
    });
    expect(recipientIssue(`${HYBRID_A}\n${KEY_A}`)).toEqual({
      key: 'admin.backup.recipients.mixed',
    });
  });

  it('reports an invalid line before a mix of kinds', () => {
    expect(recipientIssue(`${KEY_A}\n${HYBRID_A}\nnot-a-key`)).toEqual({
      key: 'admin.backup.recipients.invalid',
      params: { line: 3 },
    });
  });

  it('requires at least one recipient', () => {
    expect(recipientIssue('  \n ')).toEqual({ key: 'admin.backup.recipients.required' });
  });

  it('refuses more recipients than the contract allows', () => {
    const many = Array.from({ length: MAX_RECIPIENTS + 1 }, () => KEY_A).join('\n');
    expect(recipientIssue(many)).toEqual({
      key: 'admin.backup.recipients.tooMany',
      params: { max: MAX_RECIPIENTS },
    });
  });

  it('names the line of the first value that is not an age key', () => {
    expect(recipientIssue(`${KEY_A}\n\nAGE1-UPPER\n${KEY_B}`)).toEqual({
      key: 'admin.backup.recipients.invalid',
      params: { line: 3 },
    });
  });

  it('rejects an age secret key or a truncated key', () => {
    expect(recipientIssue('AGE-SECRET-KEY-1' + 'Q'.repeat(58))?.key).toBe(
      'admin.backup.recipients.invalid',
    );
    expect(recipientIssue('age1' + 'q'.repeat(57))?.key).toBe('admin.backup.recipients.invalid');
  });
});

describe('buildBackupRequest', () => {
  it('omits metricsSince when metrics are not included', () => {
    expect(buildBackupRequest([KEY_A], false, '720h')).toEqual({
      recipients: [KEY_A],
      includeMetrics: false,
    });
  });

  it('sends the chosen period only together with includeMetrics', () => {
    expect(buildBackupRequest([KEY_A, KEY_B], true, '2160h')).toEqual({
      recipients: [KEY_A, KEY_B],
      includeMetrics: true,
      metricsSince: '2160h',
    });
  });

  it('omits metricsSince for all metrics', () => {
    const body = buildBackupRequest([KEY_A], true, '');
    expect(body).toEqual({ recipients: [KEY_A], includeMetrics: true });
    expect(body).not.toHaveProperty('metricsSince');
  });
});

describe('backupFileName', () => {
  it('uses the file name of Content-Disposition', () => {
    expect(backupFileName('attachment; filename="pulsequorum-abc.ucbak"', 'abc')).toBe(
      'pulsequorum-abc.ucbak',
    );
  });

  it('reads an RFC 5987 encoded file name', () => {
    expect(backupFileName("attachment; filename*=UTF-8''my%20backup.ucbak", null)).toBe(
      'my backup.ucbak',
    );
  });

  it('keeps only the base name of a path', () => {
    expect(backupFileName('attachment; filename="../../etc/evil.ucbak"', null)).toBe('evil.ucbak');
  });

  it('falls back to the backup id', () => {
    expect(backupFileName(null, 'b-42')).toBe('pulsequorum-b-42.ucbak');
    expect(backupFileName('attachment', 'b-42')).toBe('pulsequorum-b-42.ucbak');
  });

  it('falls back to a generic name without an id', () => {
    expect(backupFileName(null, null)).toBe('pulsequorum-backup.ucbak');
  });
});

describe('backupErrorKey', () => {
  it.each([
    [403, 'admin.error.forbidden'],
    [422, 'admin.backup.error.invalid'],
    [429, 'admin.backup.error.busy'],
    [503, 'admin.backup.error.unavailable'],
    [500, 'admin.error.generic'],
    [undefined, 'admin.error.generic'],
  ])('maps status %s', (status, key) => {
    expect(backupErrorKey(status)).toBe(key);
  });
});

describe('backupProblemOf', () => {
  it('reads a problem body that arrived as a blob', async () => {
    const problem = {
      type: 'about:blank',
      title: 'Unprocessable Content',
      status: 422,
      detail: 'bad keys',
      errors: [{ field: '/recipients/0', message: 'not an age key' }],
    };
    const err = new HttpErrorResponse({
      status: 422,
      error: new Blob([JSON.stringify(problem)], { type: 'application/problem+json' }),
    });
    expect(await backupProblemOf(err)).toEqual(
      expect.objectContaining({ status: 422, detail: 'bad keys' }),
    );
    expect((await backupProblemOf(err))?.errors).toEqual([
      { field: '/recipients/0', message: 'not an age key' },
    ]);
  });

  it('returns null for a body that is not a problem', async () => {
    const err = new HttpErrorResponse({
      status: 503,
      error: new Blob(['<html>gateway</html>'], { type: 'text/html' }),
    });
    expect(await backupProblemOf(err)).toBeNull();
  });

  it('returns null for errors that are not HTTP errors', async () => {
    expect(await backupProblemOf(new Error('offline'))).toBeNull();
  });
});

describe('readBlobText', () => {
  it('returns the text of the blob', async () => {
    await expect(readBlobText(new Blob(['{"error":"nope"}']))).resolves.toBe('{"error":"nope"}');
  });

  it('returns null when the blob cannot be read', async () => {
    const broken = {
      text: () => Promise.reject(new Error('unreadable')),
    } as unknown as Blob;
    await expect(readBlobText(broken)).resolves.toBeNull();
  });
});
