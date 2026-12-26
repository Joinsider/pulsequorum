// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import {
  afterNextRender,
  ChangeDetectionStrategy,
  Component,
  computed,
  ElementRef,
  inject,
  Injector,
  input,
  OnInit,
  signal,
} from '@angular/core';
import { takeUntilDestroyed, toSignal } from '@angular/core/rxjs-interop';
import {
  AbstractControl,
  FormArray,
  FormControl,
  FormGroup,
  NonNullableFormBuilder,
  ReactiveFormsModule,
} from '@angular/forms';
import { MatAutocompleteModule } from '@angular/material/autocomplete';
import { MatButtonModule } from '@angular/material/button';
import { MatFormFieldModule } from '@angular/material/form-field';
import { MatInputModule } from '@angular/material/input';
import { MatSelectModule } from '@angular/material/select';
import { Router, RouterLink } from '@angular/router';
import { TranslocoDirective, TranslocoService } from '@jsverse/transloco';
import { firstValueFrom } from 'rxjs';
import { StatusPagesService } from '../../api/gen/endpoints/status-pages/status-pages.service';
import { MonitorsService } from '../../api/gen/endpoints/monitors/monitors.service';
import { Monitor, StatusPage, StatusPageInputLanguage } from '../../api/gen/model';
import { applyFieldErrors, problemOf } from '../../shared/problem';
import { Icon } from '../../shared/icon/icon';
import { PageHeader } from '../../shared/page-header';
import { loadAllMonitors, MONITOR_PAGE_SIZE } from '../maintenance/monitor-options';
import { browserTimeZone, listTimeZones } from '../maintenance/schedule';
import {
  EntryValue,
  filterMonitors,
  fromStatusPage,
  groupsLimitValidator,
  GroupValue,
  languageOf,
  movedIndex,
  pointerPath,
  prefilledEntryName,
  slugValidator,
  STATUS_PAGE_LIMITS,
  suggestSlug,
  textValidator,
  timeZoneValidator,
  toStatusPageInput,
  totalEntries,
} from './status-page-rules';

type EntryForm = FormGroup<{
  monitorId: FormControl<string>;
  name: FormControl<string>;
}>;

type GroupForm = FormGroup<{
  name: FormControl<string>;
  /** Search text of the monitor picker; not part of the API body. */
  search: FormControl<string>;
  entries: FormArray<EntryForm>;
}>;

/** Validator error keys and their translation key under statusPages.errors. */
const ERROR_TEXTS: ReadonlyArray<readonly [string, string]> = [
  ['required', 'required'],
  ['tooLong', 'tooLong'],
  ['maxlength', 'tooLong'],
  ['slugLength', 'slugLength'],
  ['slugPattern', 'slugPattern'],
  ['timezone', 'timezone'],
];

/**
 * Creates or edits a status page: general data, then groups with their entries.
 * Each entry is a monitor with a public name. Server field errors (422) are
 * shown at their field; a taken address (409) at the slug field.
 */
@Component({
  selector: 'app-status-pages-editor',
  imports: [
    ReactiveFormsModule,
    RouterLink,
    MatAutocompleteModule,
    MatButtonModule,
    MatFormFieldModule,
    MatInputModule,
    MatSelectModule,
    PageHeader,
    Icon,
    TranslocoDirective,
  ],
  template: `
    <ng-container *transloco="let t">
      <app-page-header
        [title]="
          statusPageId() ? t('statusPages.editor.editTitle') : t('statusPages.editor.newTitle')
        "
      >
        <a mat-button routerLink="/status-pages">
          <app-icon name="arrowBack" size="1.125rem" />
          {{ t('common.back') }}
        </a>
      </app-page-header>

      @if (loading()) {
        <p class="state" role="status">{{ t('common.loading') }}</p>
      } @else if (loadFailed()) {
        <div class="state" role="alert">
          <p>{{ t('statusPages.errors.loadOne') }}</p>
          <button mat-stroked-button type="button" (click)="load()">{{ t('common.retry') }}</button>
        </div>
      } @else {
        <form class="form" [formGroup]="form" (ngSubmit)="save()" novalidate>
          @if (formError(); as message) {
            <p class="notice" role="alert">{{ message }}</p>
          }
          @if (published()) {
            <p class="notice notice--info" role="status">
              {{ t('statusPages.editor.publishedNote') }}
            </p>
          }

          <section class="section">
            <h2 class="section__title">{{ t('statusPages.editor.general') }}</h2>
            <mat-form-field appearance="outline">
              <mat-label>{{ t('statusPages.editor.pageTitle') }}</mat-label>
              <input matInput formControlName="title" maxlength="100" required />
              <mat-error>{{ errorOf(form.controls.title) }}</mat-error>
            </mat-form-field>

            <mat-form-field appearance="outline">
              <mat-label>{{ t('statusPages.editor.slug') }}</mat-label>
              <input
                matInput
                formControlName="slug"
                autocomplete="off"
                autocapitalize="none"
                spellcheck="false"
                (input)="slugEdited = true"
                required
              />
              <mat-hint>{{ t('statusPages.editor.slugHint') }}</mat-hint>
              <mat-error>{{ errorOf(form.controls.slug) }}</mat-error>
            </mat-form-field>

            <mat-form-field appearance="outline">
              <mat-label>{{ t('statusPages.editor.description') }}</mat-label>
              <textarea matInput formControlName="description" rows="3" maxlength="1000"></textarea>
              <mat-error>{{ errorOf(form.controls.description) }}</mat-error>
            </mat-form-field>

            <div class="pair">
              <mat-form-field appearance="outline">
                <mat-label>{{ t('statusPages.editor.language') }}</mat-label>
                <mat-select formControlName="language">
                  <mat-option value="de">{{ t('statusPages.editor.languageDe') }}</mat-option>
                  <mat-option value="en">{{ t('statusPages.editor.languageEn') }}</mat-option>
                </mat-select>
              </mat-form-field>

              <mat-form-field appearance="outline">
                <mat-label>{{ t('statusPages.editor.zone') }}</mat-label>
                <input
                  matInput
                  formControlName="timezone"
                  autocomplete="off"
                  autocapitalize="none"
                  spellcheck="false"
                  [matAutocomplete]="zoneAuto"
                />
                <mat-autocomplete #zoneAuto="matAutocomplete">
                  @for (z of zoneOptions(); track z) {
                    <mat-option [value]="z">{{ z }}</mat-option>
                  }
                </mat-autocomplete>
                <mat-hint>{{ t('statusPages.editor.zoneHint') }}</mat-hint>
                <mat-error>{{ errorOf(form.controls.timezone) }}</mat-error>
              </mat-form-field>
            </div>
          </section>

          <section class="section" [attr.aria-labelledby]="'groups-title'">
            <div class="section__head">
              <h2 class="section__title" id="groups-title">{{ t('statusPages.editor.groups') }}</h2>
              <span class="hint" role="status">
                {{ t('statusPages.editor.counts', { entries: entryTotal(), max: maxEntries }) }}
              </span>
            </div>

            @if (form.controls.groups.hasError('groups')) {
              <p class="field-error" role="alert">{{ t('statusPages.errors.groups') }}</p>
            }
            @if (form.controls.groups.hasError('entries')) {
              <p class="field-error" role="alert">{{ t('statusPages.errors.entries') }}</p>
            }
            @if (form.controls.groups.length === 0) {
              <p class="hint">{{ t('statusPages.editor.noGroups') }}</p>
            }

            @for (g of form.controls.groups.controls; track g; let gi = $index) {
              <div class="group" [formGroup]="g">
                <div class="group__head">
                  <mat-form-field appearance="outline" class="group__name">
                    <mat-label>{{ t('statusPages.editor.groupName') }}</mat-label>
                    <input
                      matInput
                      formControlName="name"
                      maxlength="100"
                      [id]="'group-' + gi + '-name'"
                    />
                    <mat-error>{{ errorOf(g.controls.name) }}</mat-error>
                  </mat-form-field>
                  <div class="row-actions">
                    <button
                      mat-icon-button
                      type="button"
                      [disabled]="gi === 0"
                      (click)="moveGroup(gi, -1)"
                      [attr.aria-label]="
                        t('statusPages.editor.moveGroupUp', { name: groupLabel(gi) })
                      "
                    >
                      <app-icon name="arrowUpward" />
                    </button>
                    <button
                      mat-icon-button
                      type="button"
                      [disabled]="gi === form.controls.groups.length - 1"
                      (click)="moveGroup(gi, 1)"
                      [attr.aria-label]="
                        t('statusPages.editor.moveGroupDown', { name: groupLabel(gi) })
                      "
                    >
                      <app-icon name="arrowDownward" />
                    </button>
                    <button
                      mat-icon-button
                      type="button"
                      (click)="removeGroup(gi)"
                      [attr.aria-label]="
                        t('statusPages.editor.removeGroup', { name: groupLabel(gi) })
                      "
                    >
                      <app-icon name="delete" />
                    </button>
                  </div>
                </div>

                <ul class="entries" [attr.aria-label]="t('statusPages.editor.entries')">
                  @for (e of g.controls.entries.controls; track e; let ei = $index) {
                    <li class="entry" [formGroup]="e">
                      <div class="entry__monitor">
                        <span class="entry__label">{{ t('statusPages.editor.monitor') }}</span>
                        <span>{{ monitorName(e.controls.monitorId.value) }}</span>
                      </div>
                      <mat-form-field appearance="outline" class="entry__name">
                        <mat-label>{{ t('statusPages.editor.entryName') }}</mat-label>
                        <input
                          matInput
                          formControlName="name"
                          maxlength="100"
                          [id]="'group-' + gi + '-entry-' + ei + '-name'"
                        />
                        <mat-hint>{{ t('statusPages.editor.entryNameHint') }}</mat-hint>
                        <mat-error>{{ errorOf(e.controls.name) }}</mat-error>
                      </mat-form-field>
                      <div class="row-actions">
                        <button
                          mat-icon-button
                          type="button"
                          [disabled]="ei === 0"
                          (click)="moveEntry(g, gi, ei, -1)"
                          [attr.aria-label]="
                            t('statusPages.editor.moveEntryUp', { name: entryLabel(e) })
                          "
                        >
                          <app-icon name="arrowUpward" />
                        </button>
                        <button
                          mat-icon-button
                          type="button"
                          [disabled]="ei === g.controls.entries.length - 1"
                          (click)="moveEntry(g, gi, ei, 1)"
                          [attr.aria-label]="
                            t('statusPages.editor.moveEntryDown', { name: entryLabel(e) })
                          "
                        >
                          <app-icon name="arrowDownward" />
                        </button>
                        <button
                          mat-icon-button
                          type="button"
                          (click)="removeEntry(g, ei)"
                          [attr.aria-label]="
                            t('statusPages.editor.removeEntry', { name: entryLabel(e) })
                          "
                        >
                          <app-icon name="delete" />
                        </button>
                      </div>
                    </li>
                  } @empty {
                    <li class="hint">{{ t('statusPages.editor.noEntries') }}</li>
                  }
                </ul>

                <div class="picker">
                  <mat-form-field appearance="outline">
                    <mat-label>{{ t('statusPages.editor.searchMonitors') }}</mat-label>
                    <input
                      matInput
                      type="search"
                      autocomplete="off"
                      [formControl]="g.controls.search"
                      [attr.aria-describedby]="'picker-hint-' + gi"
                    />
                    <mat-hint [id]="'picker-hint-' + gi">{{
                      t('statusPages.editor.searchHint')
                    }}</mat-hint>
                  </mat-form-field>
                  @if (g.controls.search.value.trim() !== '') {
                    @let matches = matchesOf(g);
                    @if (matches.length === 0) {
                      <p class="hint">{{ t('statusPages.editor.noMonitorMatch') }}</p>
                    } @else {
                      <ul class="matches">
                        @for (m of matches; track m.id) {
                          <li>
                            <button
                              mat-stroked-button
                              type="button"
                              [disabled]="entryTotal() >= maxEntries"
                              (click)="addMonitor(g, gi, m)"
                              [attr.aria-label]="
                                t('statusPages.editor.addToGroup', {
                                  monitor: m.name,
                                  group: groupLabel(gi),
                                })
                              "
                            >
                              <app-icon name="add" size="1rem" />
                              {{ m.name }}
                            </button>
                          </li>
                        }
                      </ul>
                    }
                  }
                </div>
              </div>
            }

            <button
              mat-stroked-button
              type="button"
              class="add-group"
              [disabled]="form.controls.groups.length >= maxGroups"
              (click)="addGroup()"
            >
              <app-icon name="add" size="1.125rem" />
              {{ t('statusPages.editor.addGroup') }}
            </button>
          </section>

          <div class="actions">
            <a mat-button routerLink="/status-pages">{{ t('common.cancel') }}</a>
            <button mat-flat-button type="submit" [disabled]="saving()">
              {{ t('statusPages.editor.save') }}
            </button>
          </div>
        </form>
      }
    </ng-container>
  `,
  styles: `
    .state,
    .notice {
      margin: 1rem 0;
    }
    .state {
      display: flex;
      flex-direction: column;
      align-items: flex-start;
      gap: 0.75rem;
      color: var(--muted);
    }
    .notice {
      padding: 0.75rem 1rem;
      color: var(--danger);
      border: 1px solid var(--danger);
      border-radius: 8px;
    }
    .notice--info {
      color: var(--text);
      border-color: var(--border);
    }
    .form {
      display: flex;
      flex-direction: column;
      gap: 1rem;
      max-width: 52rem;
    }
    .section {
      display: flex;
      flex-direction: column;
      gap: 1rem;
      min-width: 0;
      padding: 1rem;
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: 12px;
    }
    .section__head {
      display: flex;
      flex-wrap: wrap;
      align-items: baseline;
      justify-content: space-between;
      gap: 0.25rem 1rem;
    }
    .section__title {
      margin: 0;
      font-size: 1rem;
    }
    mat-form-field {
      width: 100%;
    }
    .pair {
      display: grid;
      grid-template-columns: repeat(auto-fit, minmax(min(14rem, 100%), 1fr));
      align-items: start;
      gap: 1rem;
    }
    .group {
      display: flex;
      flex-direction: column;
      gap: 0.75rem;
      min-width: 0;
      padding: 0.75rem;
      border: 1px solid var(--border);
      border-radius: 8px;
    }
    .group__head,
    .entry {
      display: flex;
      flex-wrap: wrap;
      align-items: flex-start;
      gap: 0.5rem;
    }
    .group__name,
    .entry__name {
      flex: 1 1 14rem;
      min-width: 0;
    }
    .entry__monitor {
      display: flex;
      flex: 1 1 10rem;
      flex-direction: column;
      min-width: 0;
      padding-top: 0.5rem;
      overflow-wrap: anywhere;
    }
    .entry__label {
      font-size: 0.8rem;
      color: var(--muted);
    }
    .row-actions {
      display: flex;
      flex-shrink: 0;
    }
    .entries {
      display: flex;
      flex-direction: column;
      gap: 0.5rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .picker {
      display: flex;
      flex-direction: column;
      gap: 0.25rem;
    }
    .matches {
      display: flex;
      flex-wrap: wrap;
      gap: 0.5rem;
      margin: 0;
      padding: 0;
      list-style: none;
    }
    .matches button {
      max-width: 100%;
    }
    .add-group {
      align-self: flex-start;
    }
    .hint {
      margin: 0;
      font-size: 0.85rem;
      color: var(--muted);
    }
    .field-error {
      margin: 0;
      font-size: 0.85rem;
      color: var(--danger);
    }
    .actions {
      display: flex;
      flex-wrap: wrap;
      justify-content: flex-end;
      gap: 0.5rem;
    }
  `,
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class StatusPagesEditor implements OnInit {
  /** Route parameter; absent for a new page. */
  readonly statusPageId = input<string>();

  protected readonly maxGroups = STATUS_PAGE_LIMITS.groups;
  protected readonly maxEntries = STATUS_PAGE_LIMITS.entries;

  private readonly api = inject(StatusPagesService);
  private readonly monitorsApi = inject(MonitorsService);
  private readonly router = inject(Router);
  private readonly transloco = inject(TranslocoService);
  private readonly fb = inject(NonNullableFormBuilder);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef);
  private readonly injector = inject(Injector);

  private readonly browserZone = browserTimeZone();
  protected readonly zones = listTimeZones();

  protected readonly loading = signal(true);
  protected readonly loadFailed = signal(false);
  protected readonly saving = signal(false);
  protected readonly formError = signal<string | null>(null);
  protected readonly monitors = signal<Monitor[]>([]);
  protected readonly published = signal(false);

  /**
   * Once the user has typed into the slug, the title no longer changes it.
   * Edited pages keep their stored address from the start.
   */
  protected slugEdited = false;

  private readonly monitorById = computed(
    () => new Map(this.monitors().map((m) => [m.id, m.name] as const)),
  );

  protected readonly form = this.fb.group({
    title: this.fb.control('', [textValidator(STATUS_PAGE_LIMITS.titleMax, true)]),
    slug: this.fb.control('', [slugValidator]),
    description: this.fb.control('', [textValidator(STATUS_PAGE_LIMITS.descriptionMax, false)]),
    language: this.fb.control<StatusPageInputLanguage>(languageOf(this.transloco.getActiveLang())),
    timezone: this.fb.control(this.browserZone, [timeZoneValidator]),
    groups: this.fb.array<GroupForm>([], [groupsLimitValidator]),
  });

  /** Live text of the time zone field, for the autocomplete options. */
  private readonly zoneQuery = toSignal(this.form.controls.timezone.valueChanges, {
    initialValue: this.form.controls.timezone.value,
  });

  protected readonly zoneOptions = computed(() => {
    const query = (this.zoneQuery() ?? '').trim().toLowerCase();
    return this.zones.filter((z) => z.toLowerCase().includes(query)).slice(0, 100);
  });

  constructor() {
    // The title suggests the slug only while the slug was not edited by hand.
    this.form.controls.title.valueChanges.pipe(takeUntilDestroyed()).subscribe((title) => {
      if (!this.slugEdited) {
        this.form.controls.slug.setValue(suggestSlug(title), { emitEvent: false });
      }
    });
  }

  ngOnInit(): void {
    void this.load();
  }

  /** Loads all monitors and, when editing, the page. Retries after an error. */
  protected async load(): Promise<void> {
    this.loading.set(true);
    this.loadFailed.set(false);
    const id = this.statusPageId();
    try {
      const [monitors, existing] = await Promise.all([
        loadAllMonitors((cursor) =>
          firstValueFrom(this.monitorsApi.listMonitors({ cursor, limit: MONITOR_PAGE_SIZE })),
        ),
        id ? firstValueFrom(this.api.getStatusPage(id)) : Promise.resolve(null),
      ]);
      this.monitors.set(monitors);
      if (existing) {
        this.populate(existing);
      }
    } catch {
      this.loadFailed.set(true);
    } finally {
      this.loading.set(false);
    }
  }

  /** Name of a monitor for the entry view; a placeholder if it no longer exists. */
  protected monitorName(monitorId: string): string {
    return (
      this.monitorById().get(monitorId) ??
      this.transloco.translate('statusPages.editor.unknownMonitor')
    );
  }

  /** Name of a group as shown in labels, or its number while it has no name. */
  protected groupLabel(index: number): string {
    const name = this.form.controls.groups.at(index)?.controls.name.value.trim() ?? '';
    return (
      name || this.transloco.translate('statusPages.editor.groupNumber', { number: index + 1 })
    );
  }

  protected entryLabel(entry: EntryForm): string {
    return entry.controls.name.value.trim() || this.monitorName(entry.controls.monitorId.value);
  }

  /** Sum of entries over all groups. */
  protected entryTotal(): number {
    return totalEntries(this.form.controls.groups.getRawValue());
  }

  /** Monitors that match the search text of a group's picker. */
  protected matchesOf(group: GroupForm): Monitor[] {
    return filterMonitors(this.monitors(), group.controls.search.value);
  }

  /** The first failing validator of a control as text, or an empty string. */
  protected errorOf(control: AbstractControl | null): string {
    const errors = control?.errors;
    if (!errors) {
      return '';
    }
    if (typeof errors['server'] === 'string') {
      return errors['server'];
    }
    const hit = ERROR_TEXTS.find(([code]) => errors[code]);
    return hit ? this.transloco.translate(`statusPages.errors.${hit[1]}`) : '';
  }

  protected addGroup(): void {
    const groups = this.form.controls.groups;
    if (groups.length >= STATUS_PAGE_LIMITS.groups) {
      return;
    }
    groups.push(this.newGroup());
    this.focusAfterRender(`#group-${groups.length - 1}-name`);
  }

  protected removeGroup(index: number): void {
    this.form.controls.groups.removeAt(index);
  }

  /** Moves a group one step; the group keeps the focus. */
  protected moveGroup(index: number, delta: -1 | 1): void {
    const groups = this.form.controls.groups;
    const target = movedIndex(groups.length, index, delta);
    if (target === null) {
      return;
    }
    const group = groups.at(index);
    groups.removeAt(index);
    groups.insert(target, group);
    this.focusAfterRender(`#group-${target}-name`);
  }

  /** Adds a monitor as an entry; the public name starts as the monitor name. */
  protected addMonitor(group: GroupForm, groupIndex: number, monitor: Monitor): void {
    if (this.entryTotal() >= STATUS_PAGE_LIMITS.entries) {
      return;
    }
    const value: EntryValue = {
      monitorId: monitor.id,
      name: prefilledEntryName(monitor.name),
    };
    group.controls.entries.push(this.newEntry(value));
    group.controls.search.setValue('');
    this.focusAfterRender(`#group-${groupIndex}-entry-${group.controls.entries.length - 1}-name`);
  }

  protected removeEntry(group: GroupForm, index: number): void {
    group.controls.entries.removeAt(index);
  }

  protected moveEntry(group: GroupForm, groupIndex: number, index: number, delta: -1 | 1): void {
    const entries = group.controls.entries;
    const target = movedIndex(entries.length, index, delta);
    if (target === null) {
      return;
    }
    const entry = entries.at(index);
    entries.removeAt(index);
    entries.insert(target, entry);
    this.focusAfterRender(`#group-${groupIndex}-entry-${target}-name`);
  }

  protected async save(): Promise<void> {
    if (this.saving()) {
      return;
    }
    this.formError.set(null);
    if (this.form.invalid) {
      this.form.markAllAsTouched();
      this.formError.set(this.transloco.translate('statusPages.errors.validation'));
      return;
    }
    this.saving.set(true);
    try {
      const input = toStatusPageInput(this.form.getRawValue());
      const id = this.statusPageId();
      if (id) {
        await firstValueFrom(this.api.updateStatusPage(id, input));
      } else {
        await firstValueFrom(this.api.createStatusPage(input));
      }
      await this.router.navigateByUrl('/status-pages');
    } catch (err) {
      this.formError.set(this.saveErrorText(err));
    } finally {
      this.saving.set(false);
    }
  }

  /**
   * Shows the server's errors: field errors at their controls, the rest in the
   * general area. A 409 means the address is taken and is shown at the slug.
   */
  private saveErrorText(err: unknown): string {
    const problem = problemOf(err);
    if (problem?.status === 409) {
      const slug = this.form.controls.slug;
      slug.setErrors({ server: this.transloco.translate('statusPages.errors.slugTaken') });
      slug.markAsTouched();
      return this.transloco.translate('statusPages.errors.validation');
    }
    if (problem?.status === 422) {
      const unmatched = (problem.errors ?? []).filter((e) => {
        const path = pointerPath(e.field);
        return !path || this.form.get(path) === null;
      });
      const applied = applyFieldErrors(this.form, problem);
      const general = unmatched.map((e) => e.message).join(' ');
      if (applied > 0) {
        return [this.transloco.translate('statusPages.errors.validation'), general]
          .filter(Boolean)
          .join(' ');
      }
      return general || problem.detail || problem.title;
    }
    if (problem?.status === 403) {
      return this.transloco.translate('statusPages.errors.forbidden');
    }
    return this.transloco.translate('common.error');
  }

  /** Fills the form from a loaded page. The address stays as stored. */
  private populate(page: StatusPage): void {
    this.slugEdited = true;
    const value = fromStatusPage(page);
    this.published.set(page.published);
    this.form.patchValue(
      {
        title: value.title,
        slug: value.slug,
        description: value.description,
        language: value.language,
        timezone: value.timezone,
      },
      { emitEvent: false },
    );
    this.form.controls.groups.clear({ emitEvent: false });
    for (const group of value.groups) {
      this.form.controls.groups.push(this.newGroup(group), { emitEvent: false });
    }
    this.form.updateValueAndValidity();
  }

  private newGroup(value?: GroupValue): GroupForm {
    const group: GroupValue = value ?? { name: '', entries: [] };
    return this.fb.group({
      name: this.fb.control(group.name, [textValidator(STATUS_PAGE_LIMITS.nameMax, true)]),
      search: this.fb.control(''),
      entries: this.fb.array<EntryForm>(group.entries.map((e) => this.newEntry(e))),
    });
  }

  private newEntry(value: EntryValue): EntryForm {
    return this.fb.group({
      monitorId: this.fb.control(value.monitorId),
      name: this.fb.control(value.name, [textValidator(STATUS_PAGE_LIMITS.nameMax, true)]),
    });
  }

  /** Focuses an element once the view has been rendered with its new position. */
  private focusAfterRender(selector: string): void {
    afterNextRender(
      () => {
        this.host.nativeElement.querySelector<HTMLElement>(selector)?.focus();
      },
      { injector: this.injector },
    );
  }
}
