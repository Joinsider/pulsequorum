// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { ComponentFixture, TestBed } from '@angular/core/testing';
import { AbstractControl, FormArray, FormControl } from '@angular/forms';
import { TranslocoTestingModule } from '@jsverse/transloco';
import { beforeEach, describe, expect, it } from 'vitest';
import { MapEntry, SecretControl } from '../../features/monitor-editor/schema-form';
import { SecretPlaceholders, placeholderEntriesOf } from './secret-placeholders-field';
import { checkPlaceholderSecrets } from './secret-placeholders';

interface Setup {
  fixture: ComponentFixture<SecretPlaceholders>;
  text: FormControl<string>;
  rows: FormArray<AbstractControl>;
}

function setup(
  initial: string,
  options: { rows?: MapEntry[]; allOrNothing?: boolean; optional?: string[] } = {},
): Setup {
  TestBed.configureTestingModule({
    imports: [
      SecretPlaceholders,
      TranslocoTestingModule.forRoot({
        langs: { en: {} },
        translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
      }),
    ],
  });
  const text = new FormControl(initial, { nonNullable: true });
  const rows = new FormArray<AbstractControl>(options.rows ?? []);
  const fixture = TestBed.createComponent(SecretPlaceholders);
  fixture.componentRef.setInput('text', text);
  fixture.componentRef.setInput('rows', rows);
  fixture.componentRef.setInput('helpKey', 'secretPlaceholders.help.http');
  fixture.componentRef.setInput('allOrNothing', options.allOrNothing ?? false);
  fixture.componentRef.setInput('optionalNames', options.optional ?? []);
  fixture.detectChanges();
  return { fixture, text, rows };
}

function storedRow(name: string): MapEntry {
  return new MapEntry(name, new SecretControl('***', [], false), true);
}

function valueOf(rows: FormArray<AbstractControl>, name: string): SecretControl {
  const row = rows.controls.find((r) => r.get('key')?.value === name);
  return row?.get('value') as SecretControl;
}

function root(fixture: ComponentFixture<SecretPlaceholders>): HTMLElement {
  return fixture.nativeElement as HTMLElement;
}

function names(fixture: ComponentFixture<SecretPlaceholders>): readonly string[] {
  return fixture.componentInstance['names']();
}

describe('SecretPlaceholders', () => {
  beforeEach(() => {
    TestBed.resetTestingModule();
  });

  it('detects the names while the text changes and shows one input per name', () => {
    const { fixture, text, rows } = setup('a ${{One}} ${{Two}} ${{One}}');
    expect(names(fixture)).toEqual(['One', 'Two']);
    expect(rows.length).toBe(2);
    expect(root(fixture).querySelectorAll('input[type="password"]').length).toBe(2);

    text.setValue('only ${{Three}}');
    fixture.detectChanges();
    expect(names(fixture)).toEqual(['Three']);
    expect(root(fixture).querySelectorAll('input[type="password"]').length).toBe(1);
  });

  it('uses a password input with new-password autocomplete labelled by the name', () => {
    const { fixture } = setup('${{Token}}');
    const input = root(fixture).querySelector('input[type="password"]');
    expect(input?.getAttribute('autocomplete')).toBe('new-password');
    expect(root(fixture).querySelector('mat-label')?.textContent?.trim()).toBe('Token');
  });

  it('shows a stored secret as stored and keeps its mask in the entries', () => {
    const { fixture, rows } = setup('${{Token}}', { rows: [storedRow('Token')] });
    expect(root(fixture).textContent).toContain('secretPlaceholders.stored');
    expect(root(fixture).querySelector('input[type="password"]')).toBeNull();
    expect(placeholderEntriesOf(rows)).toEqual([{ name: 'Token', stored: true, value: '***' }]);
  });

  it('replaces a stored secret on request and keeps it again on undo', () => {
    const { fixture, rows } = setup('${{Token}}', { rows: [storedRow('Token')] });
    buttonWith(fixture, 'secretPlaceholders.replace')?.click();
    fixture.detectChanges();
    expect(valueOf(rows, 'Token').mode).toBe('entered');
    expect(root(fixture).querySelector('input[type="password"]')).not.toBeNull();

    buttonWith(fixture, 'common.cancel')?.click();
    fixture.detectChanges();
    expect(valueOf(rows, 'Token').mode).toBe('stored');
    expect(valueOf(rows, 'Token').value).toBe('***');
  });

  it('keeps a stored secret in the form while its placeholder is gone, and restores it', () => {
    const { fixture, text, rows } = setup('${{Token}}', { rows: [storedRow('Token')] });

    text.setValue('no placeholder');
    fixture.detectChanges();
    expect(names(fixture)).toEqual([]);
    expect(rows.length).toBe(1);
    expect(
      checkPlaceholderSecrets(text.value, placeholderEntriesOf(rows), {
        allOrNothing: true,
        optional: [],
      }).secrets,
    ).toBeUndefined();

    text.setValue('again ${{Token}}');
    fixture.detectChanges();
    expect(names(fixture)).toEqual(['Token']);
    expect(valueOf(rows, 'Token').value).toBe('***');
    expect(root(fixture).textContent).toContain('secretPlaceholders.stored');
  });

  it('requires every name once one secret is filled (all or nothing)', () => {
    const { fixture, rows } = setup('${{A}} ${{B}}', { allOrNothing: true });
    expect(rows.valid).toBe(true);

    valueOf(rows, 'A').setValue('secret');
    fixture.detectChanges();
    expect(rows.valid).toBe(false);
    expect(root(fixture).textContent).toContain('secretPlaceholders.errors.missing');

    valueOf(rows, 'B').setValue('other');
    fixture.detectChanges();
    expect(rows.valid).toBe(true);
  });

  it('accepts a text without any entered secret and says that it is sent unchanged', () => {
    const { fixture, rows } = setup('${{A}}', { allOrNothing: true });
    expect(rows.valid).toBe(true);
    expect(root(fixture).textContent).toContain('secretPlaceholders.plain');
  });

  it('requires every name that is not optional, even when nothing else is filled', () => {
    const { fixture, rows } = setup('${{event}} ${{Other}}', {
      allOrNothing: false,
      optional: ['event'],
    });
    expect(rows.valid).toBe(false);
    expect(root(fixture).textContent).toContain('secretPlaceholders.errors.missing');
    expect(root(fixture).textContent).not.toContain('secretPlaceholders.plain');
  });

  it('accepts an optional name without a secret', () => {
    const { rows } = setup('${{event}}', { allOrNothing: false, optional: ['event'] });
    expect(rows.valid).toBe(true);
  });

  it('reports a secret of more than 4096 bytes', () => {
    const { fixture, rows } = setup('${{A}}');
    valueOf(rows, 'A').setValue('ä'.repeat(2049));
    fixture.detectChanges();
    expect(rows.valid).toBe(false);
    expect(root(fixture).textContent).toContain('secretPlaceholders.errors.tooLong');
  });

  it('reports more than 20 names', () => {
    const text = Array.from({ length: 21 }, (_, i) => `\${{N${i}}}`).join(' ');
    const { fixture, rows } = setup(text);
    expect(rows.valid).toBe(false);
    expect(root(fixture).textContent).toContain('secretPlaceholders.errors.tooMany');
  });

  it('shows a server error of the list', () => {
    const { fixture, rows } = setup('${{A}}');
    rows.setErrors({ server: 'Stored secrets need the same URL origin.' });
    fixture.detectChanges();
    expect(root(fixture).textContent).toContain('Stored secrets need the same URL origin.');
  });

  it('explains the placeholder with its literal text in the help', () => {
    const { fixture } = setup('');
    expect(root(fixture).querySelector('.hint')?.textContent).toContain(
      'secretPlaceholders.help.http',
    );
    expect(fixture.componentInstance['helpParams']).toEqual({ placeholder: '${{Name}}' });
  });
});

function buttonWith(
  fixture: ComponentFixture<SecretPlaceholders>,
  label: string,
): HTMLButtonElement | undefined {
  return Array.from(root(fixture).querySelectorAll('button')).find((b) =>
    b.textContent?.includes(label),
  );
}
