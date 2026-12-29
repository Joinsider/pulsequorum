// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { TestBed } from '@angular/core/testing';
import {
  provideTransloco,
  provideTranslocoTranspiler,
  TRANSLOCO_TRANSPILER,
} from '@jsverse/transloco';
import { describe, expect, it } from 'vitest';
import { SinglePassTranspiler } from './single-pass-transpiler';

describe('SinglePassTranspiler', () => {
  function create(): SinglePassTranspiler {
    TestBed.configureTestingModule({
      providers: [
        provideTransloco({ config: { availableLangs: ['en'], defaultLang: 'en' } }),
        provideTranslocoTranspiler(SinglePassTranspiler),
      ],
    });
    return TestBed.inject(TRANSLOCO_TRANSPILER) as SinglePassTranspiler;
  }

  it('does not loop when parameter values contain interpolation syntax', () => {
    const t = create();
    expect(
      t.transpile({
        value: 'Open {{ name }}',
        params: { name: '{{name}}' },
        translation: {},
        key: 'test',
      }),
    ).toBe('Open {{name}}');

    expect(
      t.transpile({
        value: 'Open {{ name }}',
        params: { name: '{{name}}{{name}}' },
        translation: {},
        key: 'test',
      }),
    ).toBe('Open {{name}}{{name}}');
  });

  it('resolves dotted parameters and nested translation keys without infinite recursion', () => {
    const t = create();
    expect(
      t.transpile({
        value: 'Hello {{ user.name }} ({{ label }})',
        params: { user: { name: 'Alice' } },
        translation: { label: 'role: {{ user.name }}' },
        key: 'greeting',
      }),
    ).toBe('Hello Alice (role: Alice)');

    expect(
      t.transpile({
        value: '{{ a }}',
        params: {},
        translation: { a: '{{ b }}', b: '{{ a }}' },
        key: 'cycle',
      }),
    ).toBe('');
  });
});
