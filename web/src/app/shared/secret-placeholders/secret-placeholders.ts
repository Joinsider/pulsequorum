// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

/**
 * Secret placeholders `${{Name}}` (ADR 0049): a text such as the body of an HTTP
 * monitor or a webhook body template refers to a secret by name. The pure rules
 * live here; the editors turn them into form state and payloads.
 */

/** Most distinct secret names one text may use (server: maxProperties 20). */
export const MAX_PLACEHOLDER_SECRETS = 20;

/** Largest secret value in bytes of its UTF-8 encoding (server: 1..4096 bytes). */
export const MAX_PLACEHOLDER_SECRET_BYTES = 4096;

/** Placeholder of the stored value as the API returns it (ADR 0015). */
export const STORED_SECRET_MASK = '***';

/** The placeholder syntax, exactly as the server parses it. */
const PLACEHOLDER_SOURCE = String.raw`\$\{\{[ \t]*([A-Za-z_][A-Za-z0-9_-]{0,63})[ \t]*\}\}`;

/**
 * Variables of the webhook template without a dot (internal/alert/template.go).
 * `${{event}}` keeps its old meaning, so these names need no secret.
 */
export const DOTLESS_TEMPLATE_VARIABLES: readonly string[] = [
  'alertId',
  'event',
  'status',
  'previousStatus',
  'since',
  'sinceMs',
  'cause',
  'errorClass',
  'incidentId',
  'reminder',
  'confirmed',
  'message',
  'flapping',
  'changeCount',
  'verdict',
];

/** Distinct secret names of a text, in order of first appearance. */
export function placeholderNames(text: string): string[] {
  const names: string[] = [];
  for (const match of text.matchAll(new RegExp(PLACEHOLDER_SOURCE, 'g'))) {
    const name = match[1] ?? '';
    if (!names.includes(name)) {
      names.push(name);
    }
  }
  return names;
}

/** Size of a secret value in bytes (UTF-8). */
export function secretByteLength(value: string): number {
  return new TextEncoder().encode(value).length;
}

/** One row of the secret list: a name with its value as the user or the server has it. */
export interface PlaceholderEntry {
  readonly name: string;
  /** The server keeps the value; `value` is then the mask. */
  readonly stored: boolean;
  /** Typed value; empty when nothing is entered. */
  readonly value: string;
}

/**
 * How the names of a text must be filled.
 * - `allOrNothing` (HTTP body): without any value the text is sent unchanged; once
 *   one value is entered or stored, every name needs one.
 * - `optional`: names that may stay empty; they are then left out of the payload.
 *   Every other name needs a value.
 */
export interface PlaceholderOptions {
  readonly allOrNothing: boolean;
  readonly optional: readonly string[];
}

export type PlaceholderIssue =
  | { readonly kind: 'tooMany'; readonly max: number }
  | { readonly kind: 'missing'; readonly names: readonly string[] }
  | { readonly kind: 'tooLong'; readonly max: number; readonly names: readonly string[] };

export interface PlaceholderCheck {
  readonly names: readonly string[];
  readonly issues: readonly PlaceholderIssue[];
  /**
   * The payload map (name to value, `***` for stored values) with only the names
   * of the text; undefined when the map must be omitted.
   */
  readonly secrets: Record<string, string> | undefined;
}

/** Checks the names of a text against the entries and builds the payload map. */
export function checkPlaceholderSecrets(
  text: string,
  entries: readonly PlaceholderEntry[],
  options: PlaceholderOptions,
): PlaceholderCheck {
  const names = placeholderNames(text);
  const byName = new Map(entries.map((e) => [e.name, e]));
  const filled = names.filter((n) => isFilled(byName.get(n)));
  const anyFilled = filled.length > 0;

  const issues: PlaceholderIssue[] = [];
  if (names.length > MAX_PLACEHOLDER_SECRETS) {
    issues.push({ kind: 'tooMany', max: MAX_PLACEHOLDER_SECRETS });
  }
  const missing = names.filter(
    (n) =>
      !isFilled(byName.get(n)) &&
      (options.allOrNothing ? anyFilled : !options.optional.includes(n)),
  );
  if (missing.length > 0) {
    issues.push({ kind: 'missing', names: missing });
  }
  const tooLong = names.filter((n) => {
    const entry = byName.get(n);
    return (
      entry !== undefined &&
      !entry.stored &&
      secretByteLength(entry.value) > MAX_PLACEHOLDER_SECRET_BYTES
    );
  });
  if (tooLong.length > 0) {
    issues.push({ kind: 'tooLong', max: MAX_PLACEHOLDER_SECRET_BYTES, names: tooLong });
  }

  let secrets: Record<string, string> | undefined;
  if (anyFilled) {
    secrets = {};
    for (const name of filled) {
      const entry = byName.get(name);
      secrets[name] = entry?.stored ? STORED_SECRET_MASK : (entry?.value ?? '');
    }
  }
  return { names, issues, secrets };
}

function isFilled(entry: PlaceholderEntry | undefined): boolean {
  return entry !== undefined && (entry.stored || entry.value !== '');
}
