// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// runRestoreMetrics imports the metrics of the backup this cluster was
// restored from into this node's metrics.db (ADR 0038, point 5). Each further
// voter runs it next to its node. It changes only the local metrics.db, needs
// no cluster connection, and a second run changes nothing.
func runRestoreMetrics(ctx context.Context, cfg config.Config, args []string, env Env) error {
	fs := flag.NewFlagSet("restore-metrics", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	in := fs.String("in", "", "backup file with the metrics (required)")
	identityFile := fs.String("identity-file", "", "age identity file that opens the backup")
	passphraseFile := fs.String("passphrase-file", "", "read the backup passphrase from this file instead of stdin")
	fs.Usage = func() {
		_, _ = fmt.Fprint(env.Stderr, "usage: pulsequorum admin restore-metrics --in <file> (--identity-file <file> | --passphrase-file <file> | passphrase on stdin)\n\n"+
			"Imports the metrics of the backup this cluster was restored from into this node's metrics.db.\n"+
			"Run it on each further voter. It needs no cluster connection and can be repeated safely.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return usageError("%v", err)
	}
	if fs.NArg() > 0 {
		return usageError("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if err := validateRestoreFlags(*in, *identityFile, *passphraseFile); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, restoreTimeout)
	defer cancel()

	// The key is read once and used for the verification and the import.
	opener, err := backupOpener(env, *identityFile, *passphraseFile)
	if err != nil {
		return err
	}
	marker, withMetrics, err := readRestoreMarker(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	if marker == "" {
		return errors.New("this cluster was not restored from a backup; there are no restored metrics to import")
	}
	if !withMetrics {
		return fmt.Errorf("this cluster was restored from backup %s without metrics; there is nothing to import", marker)
	}

	f, err := os.Open(*in)
	if err != nil {
		return fmt.Errorf("open backup: %w", err)
	}
	defer func() { _ = f.Close() }()

	sum, err := backup.RestoreMetrics(ctx, cfg.DataDir, marker, f, opener)
	switch {
	case errors.Is(err, backup.ErrMetricsImported):
		_, _ = fmt.Fprintf(env.Stdout, "the metrics of backup %s are already imported on this node; nothing changed\n", marker)
		return nil
	case errors.Is(err, backup.ErrNoMetrics):
		return fmt.Errorf("%s contains no metrics", *in)
	case err != nil:
		return fmt.Errorf("import metrics from %s: %w", *in, err)
	}
	_, _ = fmt.Fprintf(env.Stdout, "imported the metrics of backup %s from %s\n", marker, *in)
	printMetricsCounts(env.Stdout, sum.Counts)
	return nil
}

// readRestoreMarker returns the backup ID this node's state was restored from
// and whether that backup carried metrics. The state is closed before the
// import starts.
func readRestoreMarker(ctx context.Context, dataDir string) (string, bool, error) {
	if _, err := os.Stat(filepath.Join(dataDir, sqlite.StateFile)); err != nil {
		return "", false, fmt.Errorf("no state in %s: %w", dataDir, err)
	}
	state, err := sqlite.OpenState(ctx, dataDir)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = state.Close() }()
	marker, withMetrics, err := state.RestoreMarker(ctx)
	if err != nil {
		return "", false, fmt.Errorf("read restore marker: %w", err)
	}
	return marker, withMetrics, nil
}

// printMetricsCounts prints the records of the metrics import.
func printMetricsCounts(w io.Writer, counts map[string]int64) {
	for _, typ := range []string{backup.TypeSeries, backup.TypeUptimeRollup, backup.TypeLatencyMinute} {
		_, _ = fmt.Fprintf(w, "  %-28s %d\n", typ, counts[typ])
	}
}
