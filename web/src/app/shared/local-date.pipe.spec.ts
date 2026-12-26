// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { TestBed } from '@angular/core/testing';
import { TranslocoService, TranslocoTestingModule } from '@jsverse/transloco';
import { beforeEach, describe, expect, it } from 'vitest';
import { formatLocalDate, LocalDateFormat, LocalDatePipe } from './local-date.pipe';

// Local wall-clock times: the formatted text is the same in every time zone.
const DAY = new Date(2036, 11, 24, 10, 30, 0);
const DAY_MS = DAY.getTime();

describe('formatLocalDate', () => {
  it.each<[string, LocalDateFormat, string]>([
    ['en', 'mediumDate', 'Dec 24, 2036'],
    ['de', 'mediumDate', '24.12.2036'],
  ])('formats the date only in %s (%s)', (lang, format, expected) => {
    expect(formatLocalDate(DAY_MS, format, lang)).toBe(expected);
  });

  // \s also matches the narrow no-break space some ICU versions put before AM/PM.
  it.each<[string, RegExp]>([
    ['en', /^Dec 24, 2036,\s10:30:00\sAM$/],
    ['de', /^24\.12\.2036,\s10:30:00$/],
  ])('formats date and time in %s', (lang, expected) => {
    expect(formatLocalDate(DAY_MS, 'medium', lang)).toMatch(expected);
  });
});

describe('LocalDatePipe', () => {
  let pipe: LocalDatePipe;
  let transloco: TranslocoService;

  beforeEach(() => {
    TestBed.configureTestingModule({
      imports: [
        TranslocoTestingModule.forRoot({
          langs: { en: {}, de: {} },
          translocoConfig: { availableLangs: ['en', 'de'], defaultLang: 'en' },
        }),
      ],
    });
    transloco = TestBed.inject(TranslocoService);
    pipe = TestBed.runInInjectionContext(() => new LocalDatePipe());
  });

  it('uses the given language', () => {
    expect(pipe.transform(DAY, 'mediumDate', 'de')).toBe('24.12.2036');
    expect(pipe.transform(DAY, 'mediumDate', 'en')).toBe('Dec 24, 2036');
  });

  it('defaults to the medium style with date and time', () => {
    expect(pipe.transform(DAY, undefined, 'de')).toMatch(/^24\.12\.2036,\s10:30:00$/);
  });

  it('defaults to the active Transloco language', () => {
    transloco.setActiveLang('de');
    expect(pipe.transform(DAY, 'mediumDate')).toBe('24.12.2036');

    transloco.setActiveLang('en');
    expect(pipe.transform(DAY, 'mediumDate')).toBe('Dec 24, 2036');
  });

  it('accepts an ISO string and a Date', () => {
    expect(pipe.transform(DAY.toISOString(), 'mediumDate', 'de')).toBe('24.12.2036');
    expect(pipe.transform(new Date(DAY_MS), 'mediumDate', 'de')).toBe('24.12.2036');
  });

  it('returns an empty string for null, undefined and invalid input', () => {
    expect(pipe.transform(null, 'medium', 'de')).toBe('');
    expect(pipe.transform(undefined, 'medium', 'de')).toBe('');
    expect(pipe.transform('not a date', 'medium', 'de')).toBe('');
    expect(pipe.transform(new Date('not a date'), 'medium', 'de')).toBe('');
  });
});
