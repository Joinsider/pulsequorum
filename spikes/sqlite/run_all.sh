#!/bin/sh
# Reproduces the measurement matrix from README.md. Runs serially so that the
# measurements do not influence each other. Total duration about 25 minutes.
set -eu
cd "$(dirname "$0")"
export CGO_ENABLED=0 GOWORK=off
mkdir -p results

run() { # driver variant rows think_ms conc_seconds
	local driver="$1" variant="$2" rows="$3" think_ms="$4" conc_seconds="$5"
	local log="results/$driver-$variant-$rows-think$think_ms.log"
	go run . -driver="$driver" -variant="$variant" -rows="$rows" -think-ms="$think_ms" -conc-seconds="$conc_seconds" >"$log" 2>&1
	echo "done $log"
}

# 1) 2 hours (~1.08 million rows), readers without pause
for d in modernc ncruces; do for v in rowid without-rowid; do run $d $v 1080000 0 20; done; done
# 2) 12 hours (~6.48 million rows), readers without pause
for d in modernc ncruces; do for v in rowid without-rowid; do run $d $v 6480000 0 20; done; done
# 3) 2 hours, readers with 100 ms pause between queries (rowid only, sensitivity)
for d in modernc ncruces; do run $d rowid 1080000 100 20; done

go run . -summarize
