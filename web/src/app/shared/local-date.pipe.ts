// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { inject, Pipe, PipeTransform } from '@angular/core';
import { TranslocoService } from '@jsverse/transloco';

/**
 * `medium`: date and time (like DatePipe 'medium'); `mediumDate`: date only
 * (like DatePipe 'mediumDate').
 */
export type LocalDateFormat = 'medium' | 'mediumDate';

/**
 * Formats a timestamp in the local time zone with Intl.DateTimeFormat in the
 * given language, e.g. "Dec 24, 2036" (en) or "24.12.2036" (de). Unlike
 * DatePipe, which always uses en-US in this app, the output follows the UI
 * language. Defaults to the active Transloco language. Pass the language as
 * argument so the output follows a language change:
 * `{{ ts | localDate: 'medium' : lang() }}`.
 *
 * Pure pipe: it does not tick by itself. Re-evaluate on new input.
 */
@Pipe({ name: 'localDate' })
export class LocalDatePipe implements PipeTransform {
  private readonly transloco = inject(TranslocoService);

  transform(
    value: string | Date | null | undefined,
    format: LocalDateFormat = 'medium',
    lang?: string,
  ): string {
    if (!value) {
      return '';
    }
    const time = typeof value === 'string' ? Date.parse(value) : value.getTime();
    if (Number.isNaN(time)) {
      return '';
    }
    return formatLocalDate(time, format, lang ?? this.transloco.getActiveLang());
  }
}

/** Pure formatting, separated for testing. `time` is in milliseconds since the epoch. */
export function formatLocalDate(time: number, format: LocalDateFormat, lang: string): string {
  const options: Intl.DateTimeFormatOptions =
    format === 'medium' ? { dateStyle: 'medium', timeStyle: 'medium' } : { dateStyle: 'medium' };
  return new Intl.DateTimeFormat(lang, options).format(time);
}
