// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { HttpErrorResponse } from '@angular/common/http';
import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import {
  AbstractControl,
  NonNullableFormBuilder,
  ReactiveFormsModule,
  ValidationErrors,
} from '@angular/forms';
import { MatButtonModule } from '@angular/material/button';
import { MatCheckboxModule } from '@angular/material/checkbox';
import { MatDialog, MatDialogModule, MatDialogRef } from '@angular/material/dialog';
import { MatFormFieldModule } from '@angular/material/form-field';
import { MatInputModule } from '@angular/material/input';
import { MatProgressBarModule } from '@angular/material/progress-bar';
import { MatSelectModule } from '@angular/material/select';
import { TranslocoDirective } from '@jsverse/transloco';
import { firstValueFrom } from 'rxjs';
import { ClusterService } from '../../api/gen/endpoints/cluster/cluster.service';
import {
  backupErrorKey,
  backupFileName,
  backupProblemOf,
  buildBackupRequest,
  downloadBlob,
  METRICS_PERIODS,
  parseRecipients,
  recipientIssue,
} from './backup-rules';

/** Result of a finished export: the server's backup id, if it was exposed to the SPA. */
interface BackupResult {
  readonly backupId: string | null;
}

/** Form validator: the recipient text must hold 1 to 16 age public keys. */
function recipientsValidator(control: AbstractControl): ValidationErrors | null {
  const issue = recipientIssue(String(control.value ?? ''));
  return issue ? { recipients: issue } : null;
}

/**
 * Creates an encrypted cluster backup (ADR 0038) and downloads it. Only age
 * public keys are entered here: the server encrypts to them and cannot read
 * the file, and passphrases exist only in the CLI. The input is not logged and
 * not put into the URL; the request body goes to the API as a POST.
 */
@Component({
  selector: 'app-backup-dialog',
  imports: [
    ReactiveFormsModule,
    MatDialogModule,
    MatButtonModule,
    MatCheckboxModule,
    MatFormFieldModule,
    MatInputModule,
    MatProgressBarModule,
    MatSelectModule,
    TranslocoDirective,
  ],
  templateUrl: './backup-dialog.html',
  styleUrl: './backup-dialog.scss',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class BackupDialog {
  private readonly api = inject(ClusterService);
  private readonly ref = inject<MatDialogRef<BackupDialog, void>>(MatDialogRef);

  protected readonly periods = METRICS_PERIODS;

  protected readonly form = inject(NonNullableFormBuilder).group({
    recipients: ['', [recipientsValidator]],
    includeMetrics: [false],
    metricsSince: [''],
  });

  protected readonly busy = signal(false);
  protected readonly errorKey = signal<string | null>(null);
  protected readonly errorDetail = signal<string | null>(null);
  /** Set after the download started; the form is replaced by the result. */
  protected readonly result = signal<BackupResult | null>(null);

  protected async submit(): Promise<void> {
    if (this.form.invalid || this.busy() || this.result()) {
      this.form.markAllAsTouched();
      return;
    }
    const { recipients, includeMetrics, metricsSince } = this.form.getRawValue();
    const body = buildBackupRequest(parseRecipients(recipients), includeMetrics, metricsSince);

    this.busy.set(true);
    this.errorKey.set(null);
    this.errorDetail.set(null);
    try {
      const res = await firstValueFrom(this.api.createBackup(body, { observe: 'response' }));
      if (!res.body) {
        throw new Error('backup response without body');
      }
      const backupId = res.headers.get('X-Backup-Id');
      downloadBlob(res.body, backupFileName(res.headers.get('Content-Disposition'), backupId));
      this.form.disable();
      this.result.set({ backupId });
    } catch (err) {
      await this.showError(err);
    } finally {
      this.busy.set(false);
    }
  }

  /** Field errors of a 422 go onto the recipient field; everything else shows as an alert. */
  private async showError(err: unknown): Promise<void> {
    const status = err instanceof HttpErrorResponse ? err.status : undefined;
    const problem = await backupProblemOf(err);
    const fieldErrors = (problem?.errors ?? []).filter((e) => e.field.startsWith('/recipients'));
    if (status === 422 && fieldErrors.length > 0) {
      const control = this.form.controls.recipients;
      control.setErrors({ server: fieldErrors.map((e) => e.message).join(' ') });
      control.markAsTouched();
      return;
    }
    this.errorKey.set(backupErrorKey(status));
    this.errorDetail.set(problem?.detail ?? null);
  }

  protected close(): void {
    this.ref.close();
  }
}

/** Opens the backup dialog. Backdrop clicks and Escape do not close it; the buttons do. */
export function openBackupDialog(dialog: MatDialog): void {
  dialog.open(BackupDialog, {
    width: '560px',
    maxWidth: 'calc(100vw - 32px)',
    disableClose: true,
    autoFocus: 'first-tabbable',
  });
}
