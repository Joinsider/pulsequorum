// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { Injectable } from '@angular/core';
import { DefaultTranspiler, TranspileParams, Translation, getValue } from '@jsverse/transloco';

const MAX_TRANSLATION_DEPTH = 8;

/**
 * Replaces interpolation placeholders in a single pass over the original
 * translation string so substituted parameter values containing `{{...}}`
 * are never rescanned (prevents endless loops, audit #129, #130).
 */
@Injectable()
export class SinglePassTranspiler extends DefaultTranspiler {
  override transpile(params: TranspileParams): unknown {
    const { value, params: values = {}, translation, key } = params;
    if (typeof value === 'string') {
      return this.transpileString(value, values, translation, key, 0);
    }
    return super.transpile(params);
  }

  private transpileString(
    template: string,
    params: Record<string, unknown>,
    translation: Translation,
    key: string,
    depth: number,
  ): string {
    const matcher = this.interpolationMatcher;
    const flags = matcher.flags.includes('g') ? matcher.flags : `${matcher.flags}g`;
    const regex = new RegExp(matcher.source, flags);
    return template.replace(regex, (_match, rawKey: string) => {
      const name = rawKey.trim();
      const param = getValue(params, name);
      if (param !== undefined && param !== null) {
        return String(param);
      }
      if (depth < MAX_TRANSLATION_DEPTH && translation) {
        const nested = translation[name];
        if (nested !== undefined && nested !== null) {
          return this.transpileString(String(nested), params, translation, key, depth + 1);
        }
      }
      return '';
    });
  }
}
