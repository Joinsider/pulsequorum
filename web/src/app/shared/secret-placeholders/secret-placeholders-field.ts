// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { ChangeDetectionStrategy, Component, computed, effect, input, signal } from '@angular/core';
import { AbstractControl, FormArray, ReactiveFormsModule } from '@angular/forms';
import { MatButtonModule } from '@angular/material/button';
import { MatFormFieldModule } from '@angular/material/form-field';
import { MatInputModule } from '@angular/material/input';
import { TranslocoPipe } from '@jsverse/transloco';
import { map, merge, startWith } from 'rxjs';
import { MapEntry, SecretControl } from '../../features/monitor-editor/schema-form';
import {
  PlaceholderEntry,
  PlaceholderIssue,
  checkPlaceholderSecrets,
  placeholderNames,
} from './secret-placeholders';

/** The placeholder as the help text shows it; the literal is passed as a parameter (Transloco). */
export const PLACEHOLDER_EXAMPLE = '${{Name}}';

/**
 * Secret entries of a `${{Name}}` list: one row per name, the key is the name and the
 * value a {@link SecretControl}. Rows of names that are not in the text are kept too.
 */
export function placeholderEntriesOf(rows: FormArray): PlaceholderEntry[] {
  return rows.controls.flatMap((row) => {
    const name = String(row.get('key')?.value ?? '').trim();
    const value = row.get('value');
    if (name === '' || !(value instanceof SecretControl)) {
      return [];
    }
    return [{ name, stored: value.mode === 'stored', value: value.value }];
  });
}

/**
 * Secret inputs for the `${{Name}}` placeholders of a text, shown directly below it.
 * The names are detected while the user types. A stored value stays in the form
 * when its placeholder disappears, so it is back when the placeholder returns; the
 * payload only contains the names of the text (see checkPlaceholderSecrets).
 *
 * `rows` is a FormArray of {@link MapEntry} rows; the component adds rows for new
 * names and attaches the validation of the whole list to it.
 */
@Component({
  selector: 'app-secret-placeholders',
  imports: [
    ReactiveFormsModule,
    MatButtonModule,
    MatFormFieldModule,
    MatInputModule,
    TranslocoPipe,
  ],
  template: `
    <div class="placeholders">
      <p class="hint">{{ helpKey() | transloco: helpParams }}</p>
      @for (name of names(); track name) {
        @if (secretOf(name); as sc) {
          <div class="secret">
            @if (sc.mode === 'stored') {
              <span class="secret-title">{{ name }}</span>
              <div class="secret-state">
                <span>{{ 'secretPlaceholders.stored' | transloco }}</span>
                <button mat-stroked-button type="button" (click)="sc.reveal()">
                  {{ 'secretPlaceholders.replace' | transloco }}
                </button>
              </div>
            } @else {
              <mat-form-field appearance="outline" class="full">
                <mat-label>{{ name }}</mat-label>
                <input
                  matInput
                  type="password"
                  autocomplete="new-password"
                  autocapitalize="none"
                  spellcheck="false"
                  [formControl]="sc"
                />
              </mat-form-field>
              @if (sc.stored) {
                <div class="actions">
                  <button mat-button type="button" (click)="sc.restore()">
                    {{ 'common.cancel' | transloco }}
                  </button>
                </div>
              }
            }
          </div>
        }
      }
      @if (plain()) {
        <p class="hint">{{ 'secretPlaceholders.plain' | transloco }}</p>
      }
      @for (message of messages(); track $index) {
        <p class="error-text" role="alert">{{ message.key | transloco: message.params }}</p>
      }
      @if (serverError(); as text) {
        <p class="error-text" role="alert">{{ text }}</p>
      }
    </div>
  `,
  styles: `
    .placeholders {
      display: grid;
      gap: 0.5rem;
      min-width: 0;
    }
    .full {
      width: 100%;
    }
    .hint {
      margin: 0;
      color: var(--muted);
      font-size: 0.8125rem;
      overflow-wrap: anywhere;
    }
    .secret {
      display: grid;
      gap: 0.25rem;
      min-width: 0;
    }
    .secret-title {
      color: var(--muted);
      font-size: 0.75rem;
    }
    .secret-state {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 0.5rem;
    }
    .actions {
      display: flex;
      flex-wrap: wrap;
      gap: 0.5rem;
    }
    .error-text {
      color: var(--danger);
      margin: 0;
      font-size: 0.8125rem;
    }
  `,
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class SecretPlaceholders {
  /** The text that holds the placeholders (body, body template). */
  readonly text = input.required<AbstractControl>();
  /** FormArray of {@link MapEntry} rows, one per secret name. */
  readonly rows = input.required<FormArray>();
  /** Translation key of the help text; `{{ placeholder }}` is the literal `${{Name}}`. */
  readonly helpKey = input.required<string>();
  /** All-or-nothing rule of the HTTP body (see PlaceholderOptions). */
  readonly allOrNothing = input(false);
  /** Names that may stay empty (see PlaceholderOptions). */
  readonly optionalNames = input<readonly string[]>([]);

  protected readonly helpParams = { placeholder: PLACEHOLDER_EXAMPLE };
  /** Names of the text, in order of appearance. */
  protected readonly names = signal<readonly string[]>([]);
  protected readonly issues = signal<readonly PlaceholderIssue[]>([]);
  /** All-or-nothing text without any secret: it is sent unchanged. */
  protected readonly plain = signal(false);
  protected readonly messages = computed(() => this.issues().map(issueMessage));

  constructor() {
    effect((onCleanup) => {
      const text = this.text();
      const rows = this.rows();
      rows.setValidators(() => {
        const result = checkPlaceholderSecrets(
          textValue(text),
          placeholderEntriesOf(rows),
          this.options(),
        );
        return result.issues.length > 0 ? { placeholderSecrets: { issues: result.issues } } : null;
      });
      // Rows loaded by the schema form carry the validators of a required map value.
      for (const row of rows.controls) {
        const control = row.get('value');
        if (control?.validator) {
          control.clearValidators();
          control.updateValueAndValidity({ emitEvent: false });
        }
      }
      // A text change re-validates the list; the other events only refresh the view.
      // A status change comes from the page (server error): it must not be validated away.
      const subscription = merge(
        text.valueChanges.pipe(map(() => 'text' as const)),
        rows.valueChanges.pipe(map(() => 'rows' as const)),
        rows.statusChanges.pipe(map(() => 'status' as const)),
      )
        .pipe(startWith('text' as const))
        .subscribe((source) => {
          this.refresh();
          if (source === 'text') {
            rows.updateValueAndValidity({ emitEvent: false });
          }
        });
      onCleanup(() => {
        subscription.unsubscribe();
        rows.clearValidators();
      });
    });
  }

  protected secretOf(name: string): SecretControl | null {
    const value = rowFor(this.rows(), name)?.get('value');
    return value instanceof SecretControl ? value : null;
  }

  /** Server error of the list (e.g. a 422 for a stored secret), set by the page. */
  protected serverError(): string | null {
    const server = this.rows().errors?.['server'];
    return typeof server === 'string' ? server : null;
  }

  private options(): { allOrNothing: boolean; optional: readonly string[] } {
    return { allOrNothing: this.allOrNothing(), optional: this.optionalNames() };
  }

  /** Adds rows for new names and updates what is shown. */
  private refresh(): void {
    const rows = this.rows();
    const value = textValue(this.text());
    const names = placeholderNames(value);
    for (const name of names) {
      if (!rowFor(rows, name)) {
        rows.push(new MapEntry(name, new SecretControl('', [], false), false));
      }
    }
    const result = checkPlaceholderSecrets(value, placeholderEntriesOf(rows), this.options());
    this.names.set(names);
    this.issues.set(result.issues);
    this.plain.set(this.allOrNothing() && names.length > 0 && result.secrets === undefined);
  }
}

function textValue(text: AbstractControl): string {
  return String(text.value ?? '');
}

function rowFor(rows: FormArray, name: string): AbstractControl | undefined {
  return rows.controls.find((row) => String(row.get('key')?.value ?? '').trim() === name);
}

function issueMessage(issue: PlaceholderIssue): { key: string; params: Record<string, unknown> } {
  switch (issue.kind) {
    case 'tooMany':
      return { key: 'secretPlaceholders.errors.tooMany', params: { max: issue.max } };
    case 'missing':
      return {
        key: 'secretPlaceholders.errors.missing',
        params: { names: issue.names.join(', ') },
      };
    case 'tooLong':
      return {
        key: 'secretPlaceholders.errors.tooLong',
        params: { max: issue.max, names: issue.names.join(', ') },
      };
  }
}
