// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { ComponentFixture, TestBed } from '@angular/core/testing';
import { FormGroup } from '@angular/forms';
import { TranslocoService, TranslocoTestingModule } from '@jsverse/transloco';
import { beforeEach, describe, expect, it } from 'vitest';
import { SchemaField } from './schema-field';
import { JsonSchema, buildControl, schemaI18nPrefix } from './schema-form';

const EN = {
  monitorEditor: {
    schema: {
      http: {
        url: { label: 'URL', hint: 'Full address' },
        maxBodyBytes: { label: 'Maximum response size (bytes)' },
        auth: {
          type: {
            label: 'Scheme',
            options: { basic: 'Basic' },
          },
        },
        clientCertificate: {
          label: 'Client certificate (mTLS)',
          certificate: { label: 'Certificate (PEM)' },
          privateKey: { label: 'Private key (PEM)' },
        },
      },
    },
  },
};

const DE = {
  monitorEditor: {
    schema: {
      http: {
        url: { label: 'URL', hint: 'Vollständige Adresse' },
        maxBodyBytes: { label: 'Maximale Antwortgröße (Bytes)' },
        auth: {
          type: {
            label: 'Verfahren',
            options: { basic: 'Basic' },
          },
        },
      },
    },
  },
};

const PREFIX = schemaI18nPrefix('http');

describe('SchemaField texts', () => {
  let fixture: ComponentFixture<SchemaField>;
  let transloco: TranslocoService;

  beforeEach(() => {
    TestBed.configureTestingModule({
      imports: [
        TranslocoTestingModule.forRoot({
          langs: { en: EN, de: DE },
          translocoConfig: { availableLangs: ['en', 'de'], defaultLang: 'en' },
        }),
      ],
    });
    transloco = TestBed.inject(TranslocoService);
    transloco.setTranslation(EN, 'en');
    transloco.setTranslation(DE, 'de');
    transloco.setActiveLang('en');
  });

  function create(schema: JsonSchema, path: string, value?: unknown, required = false) {
    fixture = TestBed.createComponent(SchemaField);
    fixture.componentRef.setInput('schema', schema);
    fixture.componentRef.setInput('control', buildControl(schema, value, required));
    fixture.componentRef.setInput('required', required);
    fixture.componentRef.setInput('i18nPrefix', PREFIX);
    fixture.componentRef.setInput('path', path);
    fixture.detectChanges();
    return fixture.componentInstance;
  }

  it('takes the label from the translation key', () => {
    const field = create({ type: 'string', title: 'Schema title' }, 'url');
    expect(field['title']()).toBe('URL');
  });

  it('takes the hint from the translation key before the schema description', () => {
    const field = create({ type: 'string', description: 'Schema hint' }, 'url');
    expect(field['description']()).toBe('Full address');
  });

  it('falls back to the schema title when no translation exists', () => {
    const field = create({ type: 'integer', title: 'Schema title' }, 'maxRedirects');
    expect(field['title']()).toBe('Schema title');
  });

  it('falls back to the humanized key when neither translation nor title exists', () => {
    const field = create({ type: 'integer' }, 'maxRedirects');
    expect(field['title']()).toBe('Max redirects');
  });

  it('uses the nested path for translation lookups', () => {
    const field = create({ type: 'integer' }, 'maxBodyBytes');
    expect(field['title']()).toBe('Maximum response size (bytes)');
  });

  it('prefers an explicit label input over everything else', () => {
    fixture = TestBed.createComponent(SchemaField);
    fixture.componentRef.setInput('schema', { type: 'string', title: 'Schema title' });
    fixture.componentRef.setInput('control', buildControl({ type: 'string' }, undefined, false));
    fixture.componentRef.setInput('label', '#2');
    fixture.componentRef.setInput('i18nPrefix', PREFIX);
    fixture.componentRef.setInput('path', 'url');
    fixture.detectChanges();
    expect(fixture.componentInstance['title']()).toBe('#2');
  });

  it('translates enum option labels and keeps the raw value without a translation', () => {
    const field = create({ type: 'string', enum: ['basic', 'bearer'] }, 'auth.type');
    expect(field['optionItems']()).toEqual([
      { value: 'basic', label: 'Basic' },
      { value: 'bearer', label: 'bearer' },
    ]);
  });

  it('shows the enum label in the form field', () => {
    create({ type: 'string', enum: ['basic'] }, 'auth.type');
    const label = fixture.nativeElement.querySelector('mat-label');
    expect(label?.textContent?.trim()).toBe('Scheme');
  });

  it('updates labels when the language changes at runtime', async () => {
    const field = create({ type: 'integer' }, 'maxBodyBytes');
    expect(field['title']()).toBe('Maximum response size (bytes)');

    transloco.setActiveLang('de');
    // Transloco events reach the field asynchronously (see SchemaField.revision).
    await new Promise((resolve) => setTimeout(resolve));
    fixture.detectChanges();

    expect(field['title']()).toBe('Maximale Antwortgröße (Bytes)');
    expect(field['description']()).toBe('');
  });

  it('uses the active language for hints too', async () => {
    const field = create({ type: 'string' }, 'url');
    transloco.setActiveLang('de');
    // Transloco events reach the field asynchronously (see SchemaField.revision).
    await new Promise((resolve) => setTimeout(resolve));
    fixture.detectChanges();
    expect(field['description']()).toBe('Vollständige Adresse');
  });

  it('orders the object properties by x-order', () => {
    const schema: JsonSchema = {
      type: 'object',
      required: ['url'],
      properties: {
        method: { type: 'string' },
        url: { type: 'string' },
        maxBodyBytes: { type: 'integer' },
      },
      'x-order': ['url', 'maxBodyBytes', 'method'],
    };
    const field = create(schema, '');
    expect(field['properties']().map((p) => p.key)).toEqual(['url', 'maxBodyBytes', 'method']);
  });

  it('puts required properties first when there is no x-order', () => {
    const schema: JsonSchema = {
      type: 'object',
      required: ['url'],
      properties: {
        method: { type: 'string' },
        url: { type: 'string' },
      },
    };
    const field = create(schema, '');
    expect(field['properties']().map((p) => p.key)).toEqual(['url', 'method']);
  });

  it('builds child paths below the node path', () => {
    const field = create({ type: 'object', properties: {} }, 'auth');
    expect(field['childPath']('type')).toBe('auth.type');
    const root = create({ type: 'object', properties: {} }, '');
    expect(root['childPath']('url')).toBe('url');
  });

  it('labels the client certificate object and its PEM fields', () => {
    const object = create({ type: 'object', properties: {} }, 'clientCertificate');
    expect(object['title']()).toBe('Client certificate (mTLS)');

    const certificate = create(
      { type: 'string', maxLength: 16384 },
      'clientCertificate.certificate',
      undefined,
      true,
    );
    expect(certificate['title']()).toBe('Certificate (PEM)');
  });

  it('renders long PEM strings with the PEM field instead of a single-line input', () => {
    create({ type: 'string', maxLength: 16384 }, 'clientCertificate.certificate', '', true);
    const el = fixture.nativeElement as HTMLElement;
    expect(el.querySelector('app-pem-field textarea')).not.toBeNull();
    expect(el.querySelector('input:not([type="file"])')).toBeNull();
  });

  it('keeps a stored private key masked and offers the replace action', () => {
    create(
      { type: 'string', writeOnly: true, maxLength: 16384 },
      'clientCertificate.privateKey',
      '***',
    );
    const el = fixture.nativeElement as HTMLElement;
    expect(el.textContent).toContain('monitorEditor.secret.stored');
    expect(el.querySelector('app-pem-field')).toBeNull();

    const replace = el.querySelector<HTMLButtonElement>('.secret-state button');
    replace?.click();
    fixture.detectChanges();

    expect(el.querySelector('app-pem-field textarea')).not.toBeNull();
    expect(fixture.componentInstance['secretMode']()).toBe('entered');
  });
});

describe('SchemaField controls', () => {
  let fixture: ComponentFixture<SchemaField>;

  beforeEach(() => {
    TestBed.configureTestingModule({
      imports: [
        TranslocoTestingModule.forRoot({
          langs: { en: EN, de: DE },
          translocoConfig: { availableLangs: ['en', 'de'], defaultLang: 'en' },
        }),
      ],
    });
  });

  function render(schema: JsonSchema, path: string, value?: unknown, required = false) {
    fixture = TestBed.createComponent(SchemaField);
    const control = buildControl(schema, value, required);
    fixture.componentRef.setInput('schema', schema);
    fixture.componentRef.setInput('control', control);
    fixture.componentRef.setInput('required', required);
    fixture.componentRef.setInput('i18nPrefix', PREFIX);
    fixture.componentRef.setInput('path', path);
    fixture.detectChanges();
    return { field: fixture.componentInstance, control };
  }

  function root(): HTMLElement {
    return fixture.nativeElement as HTMLElement;
  }

  function buttonWith(label: string): HTMLButtonElement | undefined {
    return [...root().querySelectorAll('button')].find((b) => b.textContent.includes(label));
  }

  it('shows a boolean as a toggle with its plain hint', () => {
    const { control } = render({ type: 'boolean', description: 'Plain hint' }, 'flag', true);

    expect(root().querySelector('mat-slide-toggle')).not.toBeNull();
    expect(root().textContent).toContain('Plain hint');
    expect(control.value).toBe(true);
  });

  it('limits a number input to the schema bounds and explains a value above the maximum', () => {
    const { control } = render({ type: 'integer', minimum: 1, maximum: 10 }, 'maxBodyBytes');
    const input = root().querySelector('input[type="number"]');

    expect(input?.getAttribute('min')).toBe('1');
    expect(input?.getAttribute('max')).toBe('10');
    control.setValue(42);
    control.markAsTouched();
    fixture.detectChanges();

    expect(root().querySelector('mat-error')?.textContent).toContain('monitorEditor.errors.max');
  });

  it('shows a server error of a number field as it is', () => {
    const { control } = render({ type: 'number' }, 'maxBodyBytes', 3);
    control.setErrors({ server: 'must be a multiple of 512' });
    control.markAsTouched();
    fixture.detectChanges();

    expect(root().querySelector('mat-error')?.textContent).toContain('must be a multiple of 512');
  });

  it('asks for a value of a required enum and shows the server text when set', () => {
    const { control } = render(
      { type: 'string', enum: ['basic', 'bearer'] },
      'auth.type',
      null,
      true,
    );
    control.setValue(null);
    control.markAsTouched();
    fixture.detectChanges();
    expect(root().querySelector('mat-error')?.textContent).toContain(
      'monitorEditor.errors.required',
    );

    control.setErrors({ server: 'unknown scheme' });
    fixture.detectChanges();
    expect(root().querySelector('mat-error')?.textContent).toContain('unknown scheme');
  });

  it('uses a URL input for a URI string and shows the server text of the field', () => {
    const { control } = render({ type: 'string', format: 'uri' }, 'url', 'https://a.example');
    expect(root().querySelector('input[type="url"]')).not.toBeNull();

    control.setErrors({ server: 'host not allowed' });
    control.markAsTouched();
    fixture.detectChanges();
    expect(root().querySelector('mat-error')?.textContent).toContain('host not allowed');
  });

  it('shows the JSON hint of a free-form value and marks invalid JSON', () => {
    const { control } = render({ type: 'object' }, 'headers', { a: 1 });
    expect(root().querySelector('textarea')?.value).toContain('"a": 1');
    expect(root().textContent).toContain('monitorEditor.fields.jsonHint');

    control.setValue('{ not json');
    control.markAsTouched();
    fixture.detectChanges();
    expect(root().querySelector('mat-error')).not.toBeNull();
  });

  it('shows an optional object as a switch and renders its properties only while enabled', () => {
    const schema: JsonSchema = {
      type: 'object',
      properties: { url: { type: 'string' } },
    };
    render(schema, 'http');
    expect(root().textContent).toContain('monitorEditor.fields.enable');
    expect(root().querySelectorAll('app-schema-field')).toHaveLength(0);

    const toggle = () =>
      root().querySelector<HTMLButtonElement>('mat-slide-toggle button[role="switch"]');
    toggle()?.click();
    fixture.detectChanges();
    expect(root().querySelectorAll('app-schema-field')).toHaveLength(1);

    toggle()?.click();
    fixture.detectChanges();
    expect(root().querySelectorAll('app-schema-field')).toHaveLength(0);
  });

  it('renders the properties of a required object at once', () => {
    render(
      {
        type: 'object',
        required: ['url'],
        properties: { url: { type: 'string' }, n: { type: 'integer' } },
      },
      'http',
      undefined,
      true,
    );

    expect(root().querySelectorAll('app-schema-field')).toHaveLength(2);
  });

  it('adds and removes the entries of a map', () => {
    const schema: JsonSchema = { type: 'object', additionalProperties: { type: 'string' } };
    const { control } = render(schema, 'headers', { 'X-Trace': 'on' });
    const entries = () => (control as unknown as { length: number }).length;
    expect(entries()).toBe(1);
    expect(root().querySelectorAll('input[readonly]').length).toBe(0);
    expect(root().querySelector<HTMLInputElement>('.entry-key input')?.value).toBe('X-Trace');

    buttonWith('monitorEditor.fields.addEntry')?.click();
    fixture.detectChanges();
    expect(root().querySelectorAll('.entry-key').length).toBe(2);

    root()
      .querySelector<HTMLButtonElement>('button[aria-label="monitorEditor.fields.remove"]')
      ?.click();
    fixture.detectChanges();
    expect(root().querySelectorAll('.entry-key').length).toBe(1);
    expect(entries()).toBe(1);
  });

  it('adds and removes the items of an array', () => {
    const schema: JsonSchema = { type: 'array', items: { type: 'string' } };
    render(schema, 'tags', ['x', 'y']);
    expect(root().querySelectorAll('.row')).toHaveLength(2);

    buttonWith('monitorEditor.fields.addItem')?.click();
    fixture.detectChanges();
    expect(root().querySelectorAll('.row')).toHaveLength(3);

    root()
      .querySelector<HTMLButtonElement>('button[aria-label="monitorEditor.fields.remove"]')
      ?.click();
    fixture.detectChanges();
    expect(root().querySelectorAll('.row')).toHaveLength(2);
  });

  it('removes a stored optional secret on request and keeps it again on undo', () => {
    render({ type: 'string', writeOnly: true }, 'token', '***');
    buttonWith('monitorEditor.secret.remove')?.click();
    fixture.detectChanges();

    expect(root().textContent).toContain('monitorEditor.secret.removed');
    buttonWith('monitorEditor.secret.keep')?.click();
    fixture.detectChanges();

    expect(root().textContent).toContain('monitorEditor.secret.stored');
  });

  it('offers no removal for a stored required secret', () => {
    render({ type: 'string', writeOnly: true }, 'token', '***', true);

    expect(buttonWith('monitorEditor.secret.remove')).toBeUndefined();
    expect(buttonWith('monitorEditor.secret.replace')).not.toBeUndefined();
  });

  it('cancels the replacement of a stored secret and shows the stored state again', () => {
    render({ type: 'string', writeOnly: true }, 'token', '***');
    buttonWith('monitorEditor.secret.replace')?.click();
    fixture.detectChanges();
    expect(root().querySelector('input[type="password"]')).not.toBeNull();

    buttonWith('common.cancel')?.click();
    fixture.detectChanges();
    expect(root().textContent).toContain('monitorEditor.secret.stored');
  });

  it('shows a new secret as a password input without any stored state', () => {
    render({ type: 'string', writeOnly: true }, 'token', '');

    expect(root().querySelector('input[type="password"]')).not.toBeNull();
    expect(root().textContent).not.toContain('monitorEditor.secret.stored');
  });
});

describe('SchemaField placeholder secrets (ADR 0049)', () => {
  const BODY_SCHEMA: JsonSchema = {
    type: 'object',
    required: ['body'],
    properties: {
      body: { type: 'string', maxLength: 65536 },
      bodySecrets: {
        type: 'object',
        additionalProperties: { type: 'string', writeOnly: true, minLength: 1, maxLength: 4096 },
      },
    },
  };

  let fixture: ComponentFixture<SchemaField>;

  beforeEach(() => {
    TestBed.configureTestingModule({
      imports: [
        TranslocoTestingModule.forRoot({
          langs: { en: {} },
          translocoConfig: { availableLangs: ['en'], defaultLang: 'en' },
        }),
      ],
    });
  });

  function create(value: unknown) {
    const control = buildControl(BODY_SCHEMA, value, true);
    fixture = TestBed.createComponent(SchemaField);
    fixture.componentRef.setInput('schema', BODY_SCHEMA);
    fixture.componentRef.setInput('control', control);
    fixture.componentRef.setInput('required', true);
    fixture.componentRef.setInput('i18nPrefix', PREFIX);
    fixture.componentRef.setInput('path', '');
    fixture.detectChanges();
    return control as FormGroup;
  }

  it('replaces the key/value list of bodySecrets by the inputs of the body placeholders', () => {
    const group = create({ body: 'x' });
    const text = fixture.nativeElement as HTMLElement;
    expect(text.textContent).not.toContain('monitorEditor.fields.addEntry');
    expect(text.querySelector('app-secret-placeholders')).not.toBeNull();
    expect(text.querySelectorAll('input[type="password"]').length).toBe(0);

    group.get('body')?.setValue('a ${{Token}}');
    fixture.detectChanges();
    expect(text.querySelectorAll('input[type="password"]').length).toBe(1);
  });

  it('shows the placeholder inputs directly below the body field', () => {
    create({ body: '${{Token}}' });
    const host = fixture.nativeElement as HTMLElement;
    const body = host.querySelector('app-secret-placeholders');
    expect(body?.previousElementSibling?.tagName.toLowerCase()).toBe('app-schema-field');
  });

  it('keeps the generic map for a schema without a body', () => {
    const schema: JsonSchema = {
      type: 'object',
      properties: {
        bodySecrets: { type: 'object', additionalProperties: { type: 'string', writeOnly: true } },
      },
    };
    fixture = TestBed.createComponent(SchemaField);
    fixture.componentRef.setInput('schema', schema);
    fixture.componentRef.setInput('control', buildControl(schema, undefined, true));
    fixture.componentRef.setInput('required', true);
    fixture.componentRef.setInput('i18nPrefix', PREFIX);
    fixture.componentRef.setInput('path', '');
    fixture.detectChanges();
    expect((fixture.nativeElement as HTMLElement).textContent).toContain(
      'monitorEditor.fields.addEntry',
    );
  });
});
