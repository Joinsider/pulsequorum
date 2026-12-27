// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { AbstractControl, ValidationErrors, ValidatorFn } from '@angular/forms';
import { StatusPage, StatusPageInput, StatusPageInputLanguage } from '../../api/gen/model';
import { isValidTimeZone } from '../maintenance/schedule';

/**
 * Limits of a status page (ADR 0046). They mirror the OpenAPI schema; the server
 * validates again, the UI only prevents input it would refuse.
 */
export const STATUS_PAGE_LIMITS = {
  groups: 20,
  entries: 100,
  nameMax: 100,
  titleMax: 100,
  descriptionMax: 1000,
  slugMin: 3,
  slugMax: 63,
} as const;

const SLUG_PATTERN = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/;

const TRANSLITERATIONS: Readonly<Record<string, string>> = {
  ä: 'ae',
  ö: 'oe',
  ü: 'ue',
  ß: 'ss',
};

/** Form model of one entry: the monitor and its public name. */
export interface EntryValue {
  monitorId: string;
  name: string;
}

/** Form model of one group. */
export interface GroupValue {
  name: string;
  entries: EntryValue[];
}

/** Flat form model of the editor. */
export interface StatusPageFormValue {
  title: string;
  slug: string;
  description: string;
  language: StatusPageInputLanguage;
  timezone: string;
  groups: GroupValue[];
}

/**
 * Removes the '-' at both ends of a text. A loop instead of a regular expression:
 * `-+$` backtracks over long runs of '-' in super-linear time.
 */
function trimDashes(text: string): string {
  let start = 0;
  let end = text.length;
  while (start < end && text[start] === '-') {
    start++;
  }
  while (end > start && text[end - 1] === '-') {
    end--;
  }
  return text.slice(start, end);
}

/**
 * Suggests a slug from a title: lower case, ä/ö/ü/ß transliterated, every other
 * run of characters replaced by one '-', no '-' at the ends, at most the maximum length.
 */
export function suggestSlug(title: string): string {
  const slug = title
    .toLowerCase()
    .replace(/[äöüß]/g, (c) => TRANSLITERATIONS[c] ?? c)
    .replace(/[^a-z0-9]+/g, '-');
  return trimDashes(trimDashes(slug).slice(0, STATUS_PAGE_LIMITS.slugMax));
}

/** Whether a slug follows the rule: 3 to 63 characters of a-z, 0-9 and '-', no '-' at the ends. */
export function isValidSlug(slug: string): boolean {
  return (
    slug.length >= STATUS_PAGE_LIMITS.slugMin &&
    slug.length <= STATUS_PAGE_LIMITS.slugMax &&
    SLUG_PATTERN.test(slug)
  );
}

/** Slug validator: `required`, `slugLength` or `slugPattern` on failure. */
export const slugValidator: ValidatorFn = (control: AbstractControl): ValidationErrors | null => {
  const slug = String(control.value ?? '');
  if (slug === '') {
    return { required: true };
  }
  if (slug.length < STATUS_PAGE_LIMITS.slugMin || slug.length > STATUS_PAGE_LIMITS.slugMax) {
    return { slugLength: true };
  }
  return SLUG_PATTERN.test(slug) ? null : { slugPattern: true };
};

/**
 * Text validator on the trimmed value: `required` when empty (if required),
 * `tooLong` above the maximum.
 */
export function textValidator(max: number, required: boolean): ValidatorFn {
  return (control: AbstractControl): ValidationErrors | null => {
    const text = String(control.value ?? '').trim();
    if (text === '') {
      return required ? { required: true } : null;
    }
    return text.length > max ? { tooLong: true } : null;
  };
}

/** Time zone validator: `required` when empty, `timezone` when the zone is unknown. */
export const timeZoneValidator: ValidatorFn = (
  control: AbstractControl,
): ValidationErrors | null => {
  const zone = String(control.value ?? '').trim();
  if (zone === '') {
    return { required: true };
  }
  return isValidTimeZone(zone) ? null : { timezone: true };
};

/** Number of entries in all groups. */
export function totalEntries(groups: readonly { readonly entries: readonly unknown[] }[]): number {
  return groups.reduce((sum, g) => sum + g.entries.length, 0);
}

/** Group count and total entry count limits, as errors `groups` or `entries`. */
export function limitErrors(
  groups: readonly { readonly entries: readonly unknown[] }[],
): ValidationErrors | null {
  if (groups.length > STATUS_PAGE_LIMITS.groups) {
    return { groups: true };
  }
  if (totalEntries(groups) > STATUS_PAGE_LIMITS.entries) {
    return { entries: true };
  }
  return null;
}

/** Validator of the groups list, applying {@link limitErrors} to the raw value. */
export const groupsLimitValidator: ValidatorFn = (control: AbstractControl) =>
  limitErrors((control.value as { entries: unknown[] }[] | null) ?? []);

/**
 * Target index of an item moved one step up (-1) or down (+1), or null if it
 * cannot move that way. The list itself is not touched.
 */
export function movedIndex(length: number, index: number, delta: -1 | 1): number | null {
  const target = index + delta;
  if (index < 0 || index >= length || target < 0 || target >= length) {
    return null;
  }
  return target;
}

/** Monitors whose name contains the query (case-insensitive), at most `limit` of them. */
export function filterMonitors<T extends { readonly name: string }>(
  monitors: readonly T[],
  query: string,
  limit = 8,
): T[] {
  const needle = query.trim().toLowerCase();
  if (needle === '') {
    return [];
  }
  return monitors.filter((m) => m.name.toLowerCase().includes(needle)).slice(0, limit);
}

/** Initial public name of a new entry: the monitor name, trimmed and cut to the name limit. */
export function prefilledEntryName(monitorName: string): string {
  return monitorName.trim().slice(0, STATUS_PAGE_LIMITS.nameMax);
}

/**
 * Public address of a page: `<base>/status/<slug>`. The base is the API base URL
 * of the runtime configuration, or the origin of the page if that is empty.
 */
export function publicStatusUrl(slug: string, apiBase: string, origin: string): string {
  const base = trimTrailingSlashes(apiBase.trim() || origin);
  return `${base}/status/${encodeURIComponent(slug)}`;
}

/** Removes the '/' at the end of a URL; a loop for the same reason as {@link trimDashes}. */
function trimTrailingSlashes(url: string): string {
  let end = url.length;
  while (end > 0 && url[end - 1] === '/') {
    end--;
  }
  return url.slice(0, end);
}

/** Language of a page for a UI language: German or English, German otherwise. */
export function languageOf(uiLanguage: string): StatusPageInputLanguage {
  return uiLanguage === 'en' ? StatusPageInputLanguage.en : StatusPageInputLanguage.de;
}

/** Empty form for a new page. */
export function emptyStatusPageValue(
  language: StatusPageInputLanguage,
  timezone: string,
): StatusPageFormValue {
  return {
    title: '',
    slug: '',
    description: '',
    language,
    timezone,
    groups: [],
  };
}

/** API body from the form: texts trimmed, an empty description left out. */
export function toStatusPageInput(value: StatusPageFormValue): StatusPageInput {
  const description = value.description.trim();
  return {
    slug: value.slug.trim(),
    title: value.title.trim(),
    ...(description === '' ? {} : { description }),
    language: value.language,
    timezone: value.timezone.trim(),
    groups: value.groups.map((g) => ({
      name: g.name.trim(),
      entries: g.entries.map((e) => ({ monitorId: e.monitorId, name: e.name.trim() })),
    })),
  };
}

/** Form model of a loaded page. */
export function fromStatusPage(page: StatusPage): StatusPageFormValue {
  return {
    title: page.title,
    slug: page.slug,
    description: page.description ?? '',
    language: page.language,
    timezone: page.timezone,
    groups: page.groups.map((g) => ({
      name: g.name,
      entries: g.entries.map((e) => ({ monitorId: e.monitorId, name: e.name })),
    })),
  };
}

/** Number of entries of a page in all groups. */
export function entryCountOf(page: Pick<StatusPage, 'groups'>): number {
  return totalEntries(page.groups);
}

/**
 * Path of a JSON pointer (RFC 6901) as segments for `FormGroup.get`, numeric
 * segments included as strings. Returns null for a pointer that is not absolute.
 */
export function pointerPath(pointer: string): string[] | null {
  if (!pointer.startsWith('/')) {
    return null;
  }
  const segments = pointer
    .slice(1)
    .split('/')
    .map((s) => s.replaceAll('~1', '/').replaceAll('~0', '~'));
  return segments.includes('') ? null : segments;
}
