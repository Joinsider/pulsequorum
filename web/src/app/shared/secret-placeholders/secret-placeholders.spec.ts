// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { describe, expect, it } from 'vitest';
import {
  MAX_PLACEHOLDER_SECRET_BYTES,
  MAX_PLACEHOLDER_SECRETS,
  PlaceholderEntry,
  PlaceholderOptions,
  checkPlaceholderSecrets,
  placeholderNames,
  secretByteLength,
} from './secret-placeholders';

const NONE: PlaceholderOptions = { allOrNothing: false, optional: [] };
const ALL_OR_NOTHING: PlaceholderOptions = { allOrNothing: true, optional: [] };

describe('placeholderNames', () => {
  it('returns the distinct names in order of first appearance', () => {
    expect(placeholderNames('a ${{Token}} b ${{Key}} c ${{Token}}')).toEqual(['Token', 'Key']);
  });

  it('accepts spaces inside the braces, letters, digits, underscore and dash', () => {
    expect(placeholderNames('${{ api_key }} ${{ A-1 }} ${{_x}}')).toEqual(['api_key', 'A-1', '_x']);
  });

  it('ignores placeholders the server does not accept', () => {
    expect(placeholderNames('${{1abc}} ${{}} ${{a.b}} {{Token}} $ {{Token}} ${Token}')).toEqual([]);
  });

  it('does not accept a name longer than 64 characters', () => {
    const long = 'a'.repeat(64);
    expect(placeholderNames(`\${{${long}}}`)).toEqual([long]);
    expect(placeholderNames(`\${{${long}a}}`)).toEqual([]);
  });

  it('counts the known variables without a dot like any other name', () => {
    expect(placeholderNames('${{event}} {{event}}')).toEqual(['event']);
  });
});

describe('secretByteLength', () => {
  it('counts UTF-8 bytes, not characters', () => {
    expect(secretByteLength('abc')).toBe(3);
    expect(secretByteLength('ä')).toBe(2);
    expect(secretByteLength('€')).toBe(3);
  });
});

describe('checkPlaceholderSecrets', () => {
  const typed = (name: string, value: string): PlaceholderEntry => ({
    name,
    stored: false,
    value,
  });
  const stored = (name: string): PlaceholderEntry => ({ name, stored: true, value: '***' });

  it('returns no secrets and no issues for a text without placeholders', () => {
    expect(checkPlaceholderSecrets('plain {"a":1}', [], ALL_OR_NOTHING)).toEqual({
      names: [],
      issues: [],
      secrets: undefined,
    });
  });

  it('sends the text unchanged when no secret is entered (all or nothing)', () => {
    const result = checkPlaceholderSecrets('${{A}} ${{B}}', [typed('A', '')], ALL_OR_NOTHING);
    expect(result.issues).toEqual([]);
    expect(result.secrets).toBeUndefined();
  });

  it('requires every name once one secret is entered (all or nothing)', () => {
    const result = checkPlaceholderSecrets(
      '${{A}} ${{B}}',
      [typed('A', 'x'), typed('B', '')],
      ALL_OR_NOTHING,
    );
    expect(result.issues).toEqual([{ kind: 'missing', names: ['B'] }]);
  });

  it('counts a stored secret as entered (all or nothing)', () => {
    const result = checkPlaceholderSecrets('${{A}}', [stored('A')], ALL_OR_NOTHING);
    expect(result.issues).toEqual([]);
    expect(result.secrets).toEqual({ A: '***' });
  });

  it('requires a value for every name that is not optional', () => {
    const result = checkPlaceholderSecrets('${{A}} ${{event}}', [typed('A', '')], {
      allOrNothing: false,
      optional: ['event'],
    });
    expect(result.issues).toEqual([{ kind: 'missing', names: ['A'] }]);
  });

  it('leaves an empty optional name out of the payload', () => {
    const result = checkPlaceholderSecrets('${{event}}', [typed('event', '')], {
      allOrNothing: false,
      optional: ['event'],
    });
    expect(result.issues).toEqual([]);
    expect(result.secrets).toBeUndefined();
  });

  it('keeps a filled optional name in the payload', () => {
    const result = checkPlaceholderSecrets('${{event}}', [typed('event', 's')], {
      allOrNothing: false,
      optional: ['event'],
    });
    expect(result.secrets).toEqual({ event: 's' });
  });

  it('builds the payload only from names of the text, in order', () => {
    const result = checkPlaceholderSecrets(
      '${{B}} ${{A}}',
      [typed('A', 'a'), stored('B'), typed('Gone', 'g')],
      ALL_OR_NOTHING,
    );
    expect(result.secrets).toEqual({ B: '***', A: 'a' });
  });

  it('reports more than 20 names', () => {
    const text = Array.from({ length: MAX_PLACEHOLDER_SECRETS + 1 }, (_, i) => `\${{N${i}}}`).join(
      ' ',
    );
    const entries = Array.from({ length: MAX_PLACEHOLDER_SECRETS + 1 }, (_, i) =>
      typed(`N${i}`, 'v'),
    );
    const result = checkPlaceholderSecrets(text, entries, NONE);
    expect(result.issues).toEqual([{ kind: 'tooMany', max: MAX_PLACEHOLDER_SECRETS }]);
  });

  it('accepts exactly 20 names', () => {
    const text = Array.from({ length: MAX_PLACEHOLDER_SECRETS }, (_, i) => `\${{N${i}}}`).join(' ');
    const entries = Array.from({ length: MAX_PLACEHOLDER_SECRETS }, (_, i) => typed(`N${i}`, 'v'));
    expect(checkPlaceholderSecrets(text, entries, NONE).issues).toEqual([]);
  });

  it('reports typed values over 4096 bytes, but not stored ones', () => {
    const tooLong = 'ä'.repeat(MAX_PLACEHOLDER_SECRET_BYTES / 2 + 1);
    const result = checkPlaceholderSecrets(
      '${{A}} ${{B}}',
      [typed('A', tooLong), stored('B')],
      NONE,
    );
    expect(result.issues).toEqual([
      { kind: 'tooLong', max: MAX_PLACEHOLDER_SECRET_BYTES, names: ['A'] },
    ]);
  });

  it('accepts a value of exactly 4096 bytes', () => {
    const exact = 'a'.repeat(MAX_PLACEHOLDER_SECRET_BYTES);
    expect(checkPlaceholderSecrets('${{A}}', [typed('A', exact)], NONE).issues).toEqual([]);
  });
});
