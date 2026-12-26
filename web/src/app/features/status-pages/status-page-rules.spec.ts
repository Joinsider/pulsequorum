// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { FormControl } from '@angular/forms';
import { describe, expect, it } from 'vitest';
import { StatusPage, StatusPageInputLanguage } from '../../api/gen/model';
import {
  emptyStatusPageValue,
  entryCountOf,
  filterMonitors,
  fromStatusPage,
  groupsLimitValidator,
  isValidSlug,
  languageOf,
  limitErrors,
  movedIndex,
  pointerPath,
  prefilledEntryName,
  publicStatusUrl,
  slugValidator,
  StatusPageFormValue,
  suggestSlug,
  textValidator,
  timeZoneValidator,
  toStatusPageInput,
  totalEntries,
} from './status-page-rules';

describe('suggestSlug', () => {
  it.each([
    ['Status Berlin', 'status-berlin'],
    ['Größe & Übersicht', 'groesse-uebersicht'],
    ['Öffentlicher Status (Prod)', 'oeffentlicher-status-prod'],
    ['  --Hello__World!!  ', 'hello-world'],
    ['Straße', 'strasse'],
    ['ÄÖÜ', 'aeoeue'],
    ['!!!', ''],
    ['', ''],
  ])('suggests a slug for %j', (title, expected) => {
    expect(suggestSlug(title)).toBe(expected);
  });

  it('cuts the suggestion to the slug maximum and leaves no trailing dash', () => {
    const title = 'a'.repeat(62) + ' b';
    const slug = suggestSlug(title);
    expect(slug.length).toBeLessThanOrEqual(63);
    expect(slug.endsWith('-')).toBe(false);
    expect(slug).toBe('a'.repeat(62));
  });
});

describe('suggestSlug with long inputs', () => {
  it('handles a long run of dashes and separators in linear time', () => {
    const title = '-'.repeat(100000) + 'a' + '-'.repeat(100000);
    expect(suggestSlug(title)).toBe('a');
  });

  it('handles a long run of separator characters between words', () => {
    const title = 'word' + ' !'.repeat(50000) + 'end';
    expect(suggestSlug(title)).toBe('word-end');
  });

  it('cuts a long title and keeps only the cut text without trailing dashes', () => {
    const title = 'x'.repeat(62) + '-'.repeat(50000) + 'y';
    expect(suggestSlug(title)).toBe('x'.repeat(62));
  });
});

describe('isValidSlug and slugValidator', () => {
  it.each(['abc', 'status-1', 'a'.repeat(63), '0-9-x'])('accepts %j', (slug) => {
    expect(isValidSlug(slug)).toBe(true);
    expect(slugValidator(new FormControl(slug))).toBeNull();
  });

  it.each([
    ['', { required: true }],
    ['ab', { slugLength: true }],
    ['a'.repeat(64), { slugLength: true }],
    ['-abc', { slugPattern: true }],
    ['abc-', { slugPattern: true }],
    ['Abc', { slugPattern: true }],
    ['a_b', { slugPattern: true }],
    ['äbc', { slugPattern: true }],
  ])('rejects %j', (slug, error) => {
    expect(isValidSlug(slug)).toBe(false);
    expect(slugValidator(new FormControl(slug))).toEqual(error);
  });
});

describe('textValidator', () => {
  it('requires a non-blank text up to the maximum', () => {
    const v = textValidator(100, true);
    expect(v(new FormControl('   '))).toEqual({ required: true });
    expect(v(new FormControl(' x '))).toBeNull();
    expect(v(new FormControl('a'.repeat(100)))).toBeNull();
    expect(v(new FormControl('a'.repeat(101)))).toEqual({ tooLong: true });
  });

  it('accepts an empty text when not required', () => {
    expect(textValidator(1000, false)(new FormControl(''))).toBeNull();
  });
});

describe('timeZoneValidator', () => {
  it('accepts IANA zones and rejects blanks and unknown names', () => {
    expect(timeZoneValidator(new FormControl('Europe/Berlin'))).toBeNull();
    expect(timeZoneValidator(new FormControl(''))).toEqual({ required: true });
    expect(timeZoneValidator(new FormControl('Mars/Base'))).toEqual({ timezone: true });
  });
});

describe('limits', () => {
  const group = (entries: number) => ({ entries: Array.from({ length: entries }, () => ({})) });

  it('counts the entries of all groups', () => {
    expect(totalEntries([group(2), group(3)])).toBe(5);
    expect(totalEntries([])).toBe(0);
  });

  it('allows 20 groups and 100 entries, refuses more', () => {
    expect(limitErrors(Array.from({ length: 20 }, () => group(0)))).toBeNull();
    expect(limitErrors(Array.from({ length: 21 }, () => group(0)))).toEqual({ groups: true });
    expect(limitErrors([group(50), group(50)])).toBeNull();
    expect(limitErrors([group(50), group(51)])).toEqual({ entries: true });
  });

  it('applies the limits to the raw value of a groups control', () => {
    const raw = Array.from({ length: 21 }, () => ({ name: 'g', entries: [] }));
    expect(groupsLimitValidator(new FormControl(raw))).toEqual({ groups: true });
    expect(groupsLimitValidator(new FormControl(null))).toBeNull();
  });
});

describe('movedIndex', () => {
  it('moves one step within the list', () => {
    expect(movedIndex(3, 1, -1)).toBe(0);
    expect(movedIndex(3, 1, 1)).toBe(2);
  });

  it('refuses moves past either end and invalid indexes', () => {
    expect(movedIndex(3, 0, -1)).toBeNull();
    expect(movedIndex(3, 2, 1)).toBeNull();
    expect(movedIndex(3, 3, 1)).toBeNull();
    expect(movedIndex(0, 0, 1)).toBeNull();
  });
});

describe('filterMonitors', () => {
  const monitors = [
    { id: '1', name: 'API Gateway' },
    { id: '2', name: 'Database' },
    { id: '3', name: 'api-internal' },
  ];

  it('matches names case-insensitively', () => {
    expect(filterMonitors(monitors, ' API ').map((m) => m.id)).toEqual(['1', '3']);
  });

  it('returns nothing for a blank query and caps the result', () => {
    expect(filterMonitors(monitors, '  ')).toEqual([]);
    expect(filterMonitors(monitors, 'a', 1)).toHaveLength(1);
  });
});

describe('prefilledEntryName', () => {
  it('trims the monitor name and cuts it to the name limit', () => {
    expect(prefilledEntryName('  Web  ')).toBe('Web');
    expect(prefilledEntryName('x'.repeat(150))).toHaveLength(100);
  });
});

describe('publicStatusUrl', () => {
  it('uses the API base URL when there is one', () => {
    expect(
      publicStatusUrl('berlin', 'https://node-a.example.test:8443/', 'https://ui.example'),
    ).toBe('https://node-a.example.test:8443/status/berlin');
  });

  it('falls back to the page origin for a same-origin API', () => {
    expect(publicStatusUrl('berlin', '', 'https://ui.example')).toBe(
      'https://ui.example/status/berlin',
    );
  });
});

describe('languageOf', () => {
  it('maps English to en and everything else to de', () => {
    expect(languageOf('en')).toBe(StatusPageInputLanguage.en);
    expect(languageOf('de')).toBe(StatusPageInputLanguage.de);
    expect(languageOf('fr')).toBe(StatusPageInputLanguage.de);
  });
});

describe('pointerPath', () => {
  it('splits a JSON pointer into form path segments', () => {
    expect(pointerPath('/groups/0/entries/1/name')).toEqual([
      'groups',
      '0',
      'entries',
      '1',
      'name',
    ]);
    expect(pointerPath('/a~1b/c~0d')).toEqual(['a/b', 'c~d']);
  });

  it('returns null for relative or empty segments', () => {
    expect(pointerPath('groups/0')).toBeNull();
    expect(pointerPath('/groups//name')).toBeNull();
  });
});

describe('publicStatusUrl with long inputs', () => {
  it('removes a long run of trailing slashes from the base URL', () => {
    const base = 'https://example.org' + '/'.repeat(100000);
    expect(publicStatusUrl('ops', base, 'https://ignored.example')).toBe(
      'https://example.org/status/ops',
    );
  });

  it('uses the origin, without trailing slashes, when the base URL is blank', () => {
    expect(publicStatusUrl('ops', '   ', 'https://origin.example//')).toBe(
      'https://origin.example/status/ops',
    );
  });
});

describe('toStatusPageInput and fromStatusPage', () => {
  const form: StatusPageFormValue = {
    title: '  Status Berlin  ',
    slug: 'status-berlin',
    description: '  Öffentliche Seite  ',
    language: StatusPageInputLanguage.de,
    timezone: ' Europe/Berlin ',
    groups: [
      {
        name: ' Web ',
        entries: [
          { monitorId: 'm1', name: ' Website ' },
          { monitorId: 'm1', name: 'Website (EU)' },
        ],
      },
      { name: 'Leer', entries: [] },
    ],
  };

  it('trims the texts and keeps every entry, including a repeated monitor', () => {
    expect(toStatusPageInput(form)).toEqual({
      slug: 'status-berlin',
      title: 'Status Berlin',
      description: 'Öffentliche Seite',
      language: 'de',
      timezone: 'Europe/Berlin',
      groups: [
        {
          name: 'Web',
          entries: [
            { monitorId: 'm1', name: 'Website' },
            { monitorId: 'm1', name: 'Website (EU)' },
          ],
        },
        { name: 'Leer', entries: [] },
      ],
    });
  });

  it('leaves out an empty description', () => {
    const input = toStatusPageInput({ ...form, description: '   ' });
    expect(input).not.toHaveProperty('description');
  });

  it('maps a loaded page back to the form model', () => {
    const page: StatusPage = {
      id: 'sp1',
      published: true,
      createdAt: '2026-01-01T00:00:00Z',
      updatedAt: '2026-01-02T00:00:00Z',
      slug: 'status-berlin',
      title: 'Status Berlin',
      language: StatusPageInputLanguage.en,
      timezone: 'UTC',
      groups: [{ name: 'Web', entries: [{ monitorId: 'm1', name: 'Website' }] }],
    };
    const value = fromStatusPage(page);
    expect(value).toEqual({
      title: 'Status Berlin',
      slug: 'status-berlin',
      description: '',
      language: 'en',
      timezone: 'UTC',
      groups: [{ name: 'Web', entries: [{ monitorId: 'm1', name: 'Website' }] }],
    });
    expect(entryCountOf(page)).toBe(1);
    expect(emptyStatusPageValue('de', 'UTC').groups).toEqual([]);
  });
});
