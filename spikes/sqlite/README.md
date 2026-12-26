# SQLite spike: modernc.org/sqlite vs. github.com/ncruces/go-sqlite3

Roadmap AP-0.15, open point O-07. Reference: ADR 0004 (persistence layer), PF-22..24.
Throwaway spike under `spikes/`, not to be taken over into product code.

## Question

Which CGO-free SQLite driver fits the heartbeat load (batch insert, range query, retention delete)?
ADR 0004 says: `modernc` stays, unless `ncruces` is better by more than a factor of 2 in the benchmark.

## Setup

- Drivers: `modernc.org/sqlite v1.60.1`, `github.com/ncruces/go-sqlite3 v0.35.6` (via `driver`, through `database/sql`).
  The package `github.com/ncruces/go-sqlite3/embed` is no longer needed (according to its source it is deprecated) and is therefore not imported.
- Build and run with `CGO_ENABLED=0`.
- File DB in the temp directory, newly created for each run, deleted afterwards.
- Pragmas via the DSN (identical for both drivers):
  - Write handle: `auto_vacuum(INCREMENTAL)`, `journal_mode(WAL)`, `journal_size_limit(67108864)`, `busy_timeout(5000)`, `synchronous(NORMAL)`, `foreign_keys(1)`, `_txlock=immediate`, `SetMaxOpenConns(1)`.
  - Read handle: `mode=ro`, `busy_timeout(5000)`, `synchronous(NORMAL)`, `foreign_keys(1)`, max. 8 connections.
- Read-back: the write handle checks all pragmas via `PRAGMA`. The read pool holds all 8 connections at the same time and checks each one individually. On a deviation the run aborts. All runs passed this check (write handle: `journal_mode=wal`, `busy_timeout=5000`, `synchronous=1`, `foreign_keys=1`, `auto_vacuum=2`, `journal_size_limit=67108864`; readers: 8/8 connections OK).
- Schema as in the task. Additionally `NOT NULL` on all columns except `latency_ms`, `error_class`, `message`. With `WITHOUT ROWID` this is anyway mandatory for the PK columns. The indexes are `(monitor_id, ts_ms)` and `(ts_ms)`.
- Data model: 1,000 monitors, 3 nodes, 20 s interval. Each node checks each monitor in every interval. This yields 3,000 rows per interval, i.e. about 13 million rows/day. 20 tenants, one incarnation per node, `seq = interval * 1000 + monitor index`.
- Machine: Apple M4 Pro (14 CPU cores: 10 performance, 4 efficiency), 24 GB RAM, `Darwin 27.0.0 arm64` (`uname -a`), Go 1.27.2 `darwin/arm64`, `machdep.cpu.brand_string = Apple M4 Pro`. This is a notebook, not a server. Background load cannot be ruled out.

### Measurements performed

**2 hours (1,080,000 rows)** and **12 hours (6,480,000 rows)** were measured for each combination of driver and table variant. In addition there was a sensitivity run with a 100 ms pause between the reader queries (2 hours, `rowid` only).

The **2-day target size (about 26 million rows) was not run**. At about 30,000 rows/s the load alone would take about 15 minutes per combination. That would have exceeded the 20-minute limit. The 2-day values below are linear extrapolations from 2 h and 12 h.

Per run:
1. **Batch insert:** 500 rows per transaction, `INSERT ... ON CONFLICT DO NOTHING`, prepared statement in the transaction. Throughput and duration per transaction are measured.
2. **Concurrent load:** 30 seconds (`-conc-seconds`, 20 s in the run) one writer continuing to insert intervals, plus 8 readers. Readers query `SELECT ts_ms,status,latency_ms FROM heartbeats WHERE monitor_id=? AND ts_ms BETWEEN ? AND ?` with a 24-hour window on random monitors. Without a pause the readers run at full capacity. Measured are reader p50/p95/max, write throughput, the number of `SQLITE_BUSY`, and the maximum WAL size (sampled every 100 ms).
3. **Retention:** Delete all rows before the middle of the loaded data, in batches of 5,000 rows, each batch in its own immediate transaction. Measured are total time, batch p95 and max (transaction duration as an approximation of the write lock). Then `PRAGMA incremental_vacuum`, DB size, WAL size and freelist before and after.
4. **DB size per million rows:** file size after load and `wal_checkpoint(TRUNCATE)`, divided by the loaded millions of rows. Includes indexes.
5. **Cross-compilation:** `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./...` succeeds for the module with both drivers.

## Results

Complete table: `RESULTS.md` (generated from `results/*.json`). Individual runs with logs: `results/*.log`.

### Batch insert and load

Insert throughput (rows/s, run without readers, or load phase):

| Driver | Table | 2 h | 12 h |
|---|---|---|---|
| modernc | rowid | 37,699 | 25,397 |
| modernc | WITHOUT ROWID | 38,748 | 30,601 |
| ncruces | rowid | 34,741 | 32,348 |
| ncruces | WITHOUT ROWID | 29,407 | 29,985 |

Concurrent load (1 writer + 8 readers, readers without pause):

| Driver | Table | Writing (rows/s) | Reader p50 / p95 (ms) | Max. WAL (MB) | SQLITE_BUSY |
|---|---|---|---|---|---|
| modernc | rowid, 2 h | 12,119 | 18.0 / 21.8 | 1,264 | 0 |
| modernc | WITHOUT ROWID, 2 h | 11,349 | 26.4 / 33.5 | 1,270 | 0 |
| ncruces | rowid, 2 h | 23,345 | 10.0 / 14.7 | 2,415 | 0 |
| ncruces | WITHOUT ROWID, 2 h | 24,114 | 11.3 / 14.5 | 2,716 | 0 |
| modernc | rowid, 12 h | 12,708 | 101.5 / 168.0 | 1,397 | 0 |
| modernc | WITHOUT ROWID, 12 h | 10,320 | 155.4 / 171.6 | 1,259 | 0 |
| ncruces | rowid, 12 h | 37,685 | 50.6 / 66.2 | 4,119 | 0 |
| ncruces | WITHOUT ROWID, 12 h | 31,391 | 60.7 / 75.1 | 3,834 | 0 |

Sensitivity run, 2 h, `rowid`, readers with 100 ms pause:

| Driver | Writing (rows/s) | Reader p50 / p95 (ms) | Max. WAL (MB) |
|---|---|---|---|
| modernc | 33,376 | 18.2 / 31.1 | 12.9 |
| ncruces | 31,147 | 3.8 / 13.2 | 10.5 |

Across all 10 runs there were **0 SQLITE_BUSY errors** and **0 other errors**.

### Retention, size, vacuum

| Driver | Table | Retention total (s), 2 h / 12 h | Batch p95 / max (ms), 12 h | DB after load (MB), 12 h | DB after delete (MB) | DB after incremental_vacuum (MB) | Vacuum (s) |
|---|---|---|---|---|---|---|---|
| modernc | rowid | 4.6 / 30.5 | 51.9 / 65.0 | 795 | 827 | 433 | 1.6 |
| modernc | WITHOUT ROWID | 5.9 / 36.9 | 71.5 / 132.6 | 823 | 849 | 441 | 2.4 |
| ncruces | rowid | 14.8 / 34.5 | 60.8 / 90.2 | 795 | 888 | 494 | 1.9 |
| ncruces | WITHOUT ROWID | 6.0 / 41.7 | 72.9 / 110.3 | 823 | 903 | 495 | 2.5 |

In the 12-hour run the retention deleted 3,240,000 rows in 648 batches. The freelist after the delete was around 100,000 to 104,000 pages and was completely free after `incremental_vacuum`. The WAL file was 0 MB after the checkpoint in each case.

**DB size per million rows:** 122 MB (rowid, both drivers, identical file formats) and 128 MB (WITHOUT ROWID). That is about 4.7% more for WITHOUT ROWID.

### 2-day extrapolation (not measured)

Linear projection from 12 h for 26 million rows:
- DB size: about 3.2 GB (rowid) resp. about 3.3 GB (WITHOUT ROWID), before vacuum.
- Load at about 30,000 rows/s: about 15 minutes.
- Retention of half (about 13 million rows): about 2 to 2.5 minutes.
- Reader query: the 24-hour window then returns about 12,960 instead of 6,480 rows. With linear behavior the result would be about twice as expensive as in the 12-hour run. This corresponds to about 200 ms p50 for modernc and about 100 ms for ncruces under full load.

The extrapolation is rough. It ignores the cache effect (see below).

### Cross-compilation

`GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./...` for the module: **successful** with both drivers.

## Observations and surprises

1. **Order of the DSN pragmas is critical.** If `journal_mode(WAL)` is set before `auto_vacuum(INCREMENTAL)`, `ncruces` keeps `auto_vacuum=0`, even with an explicit `PRAGMA auto_vacuum=…` afterwards. SQLite writes the file header when switching to WAL, and after that the mode can no longer be changed. `modernc` tolerated the other order. In the spike `auto_vacuum` therefore comes first. The read-back self-test from ADR 0004 found exactly this error. The test is therefore necessary.

2. **`journal_size_limit` is a connection setting.** On the read connections, `PRAGMA journal_size_limit` shows the value `-1`. The self-test therefore checks this value only on the write handle.

3. **WAL grows strongly under overlapping reader load.** With eight readers without pause, the WAL file grew to 1.3 GB (modernc) resp. 2.4 to 4.1 GB (ncruces). The reason is overlapping read snapshots. The checkpoint then cannot reset the WAL to zero. With a 100 ms pause between the queries, the WAL stayed at 10 to 13 MB. This confirms the warning from ADR 0004 about WAL growth caused by read transactions. The countermeasures are short read transactions and gaps between readers, so that a checkpoint TRUNCATE can complete. On the production side this includes monitoring the WAL size as a metric.

4. **Insert throughput falls with DB size.** In the debug run it dropped from about 110,000 to about 36,000 rows/s while the database grew to about 130 MB. The cause is probably the default page cache (2 MB), which the spike did not increase. This is not measured. A `cache_size` setting would be the next step if insert throughput becomes critical.

5. **Readers do not behave the same.** Without pause, `ncruces` is about 1.8 to 2 times faster on read time (2 h: 10 ms vs. 18 ms p50; 12 h: 51 ms vs. 102 ms p50). With a 100 ms pause the difference is larger (3.8 ms vs. 18.2 ms p50).

6. **Individual outliers.** The maximum transaction duration in the load phase was between about 0.7 and 4.7 seconds in several runs (e.g. `modernc` rowid 12 h: 4,731 ms). The p95 values are stable. The outliers are not explained. Presumably system processes disturb the notebook run. A retention batch of `ncruces` rowid 2 h had a max of 538 ms, which is above the 200 ms target. In the 12-hour run and the pause run the value was 90 and 54 ms respectively. A single value, not reproduced.

7. **The retention approach holds the 200 ms target.** In the 12-hour run the batch p95 was between 52 and 73 ms, the maximum between 65 and 133 ms. The deletion is therefore tolerable for the write lock. Without `incremental_vacuum`, by contrast, the file stays at full size. The vacuum takes only 1.6 to 2.5 s, but frees about half of the space.

## Recommendation

**Driver:** keep `modernc` (ADR 0004). The threshold of a factor of 2 is only partly reached. The assessment:

- Insert throughput without readers: between 0.9 and 1.3 times, so no clear difference. Below the threshold.
- Retention: roughly equal. Below the threshold.
- Size: identical.
- Read times: 2 times in the 12-hour run (p50 51 vs. 102 ms, p95 66 vs. 168 ms), 2.4 times p95 with a 100 ms pause (13.2 vs. 31.1 ms) and 4.8 times p50 with pause (3.8 vs. 18.2 ms). This is close to or above the threshold.
- Writing under full load: about 3 times in favor of `ncruces` (37,685 vs. 12,708 rows/s). With pause, equal (31,147 vs. 33,376).
- WAL growth under full load: 2 to 3 times larger with `ncruces`. This is a disadvantage for `ncruces`.

The read advantages of `ncruces` are real. However, they are not unambiguous and come from single runs on a notebook. The WAL disadvantage weighs heavily in operation. A switch to `ncruces` would, under ADR 0004, require a supplementary ADR. The decision lies with the project owner. Recommendation: `modernc` stays. A repetition of the read measurement on more stable hardware would be the basis for a later switch.

**Table variant:** `rowid` (default). The file size is about 5% smaller. Readers are faster under full load (modernc 102 vs. 155 ms p50, ncruces 51 vs. 61 ms p50). For insert and retention, `WITHOUT ROWID` shows no consistent advantage. The possible advantage of `WITHOUT ROWID` (clustered PK) presumably does not apply to this query, because it runs over `(monitor_id, ts_ms)` and then loads the rows.

## Limits

- One run per configuration, no repetitions, no confidence intervals. The variation between runs is in part considerable (e.g. insert throughput 25 to 39 k rows/s).
- Notebook, not server hardware. Background activity is possible.
- 2 days not run; results for it are linear extrapolations.
- The retention duration measures the transaction including commit. This corresponds to the write lock, but is not the exact internal lock duration.

## Files

- `main.go`: driver setup, pragma self-test, measurement phases, summary table (`-summarize`).
- `bench.go`: data generator, schema, insert, read and write load, retention, helper functions.
- `run_all.sh`: the entire measurement matrix (about 25 minutes).
- `go.mod`, `go.sum`: module `pulsequorum/spikes/sqlite`, dependencies `modernc.org/sqlite v1.60.1`, `github.com/ncruces/go-sqlite3 v0.35.6`.
- `results/*.json`, `results/*.log`: raw data and logs per run.
- `RESULTS.md`: result tables, generated.

Reproduce: `./run_all.sh` or individually `CGO_ENABLED=0 go run . -driver=modernc -variant=rowid -rows=1080000 -think-ms=0 -conc-seconds=20`. Then `go run . -summarize`.
