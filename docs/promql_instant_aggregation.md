---
title: Query execution and ingestion in Prom++
---

# Query execution and ingestion in Prom++

This page describes the Prom++ query engine, the native head reader and
the ingestion controls that affect concurrent reads. All modes read the
current samples. Plans can retain label projections and row membership.
They never retain a PromQL result. No changes to queries, recording rules,
scraped metric names or the storage format are required.

## Choosing an execution mode

| Startup option | What changes |
| --- | --- |
| No additional flag | The server enables instant vectors, validated label layouts, native batch reads and eligible streaming range operations. |
| `--no-query.instant-plans` | Select the matrix evaluator. It can reduce a single float per series in place for instant `sum` and `max`. |
| `--no-query.instant-plans --enable-feature=promql-instant-vectors` | Use vectors for eligible instant queries without retaining plans across evaluations. |

The default is set by the Prom++ server. Programs using the Go library
still choose these features through `promql.EngineOpts`. The original
`--enable-feature=promql-instant-plans` is accepted for compatibility.
The explicit opt-out takes precedence, so a deployment can roll back by
adding one flag and restarting. Storage lifetime fixes, postings seeks, bounded
HTTP compression reuse and rule allocation changes apply independently.
To compare builds, use the same head, expressions, timestamps, concurrency
and background load. Record the flags along with the revision. A single
first request group is one observation.

### Matrix evaluation

For an instant float sum or maximum, the evaluator first checks the entire
input. Each series must own one float at the evaluation timestamp and no
histogram. A failing last row must leave every earlier row intact for the
matrix evaluator. Range queries, subqueries and `without` keep the existing
matrix aggregation implementation.

One incoming row can create at most one group. Before reading row i, the
result therefore occupies at most the first i slots. The evaluator reads
each value before writing to the prefix. It preserves first-seen order,
compensated addition and positional name-removal flags. Only the unused
suffix returns to the point pools. A small result receives its own slice
of headers so it can release a large input.

With packed labels, the ordinary engine has 16 slots for immutable grouping
plans. An entry admits 1,024 to 16,384 rows, up to 32 grouping names of at
most 256 bytes each and 512 KiB of input label bytes. The retained payload
is under 26 MiB per engine on amd64, excluding allocator rounding, concurrent
builders and readers finishing with an older plan. Hashes choose a candidate
and guide admission. Reuse requires equality of every ordered label set and
grouping name. A collision can evict a plan without changing the answer.

### Vector and batch evaluation

The vector and matrix plan budgets are mutually exclusive. In plans mode
a 64 MiB least-recently-used table accounts for published layouts. Readers
can still hold an evicted layout until evaluation ends. Symbol-table and
slice label builds skip plans that require the packed representation.

The selector requests batches only for supported expression paths. A
storage batch belongs to a query and identifies its storage domain. A
domain change, a different row count, or any mismatch in series IDs or
shard boundaries invalidates reuse. The evaluator still checks for stale
and missing samples at the requested time. The ordinary series interface
remains available to readers without batch support.

The head can resolve matching IDs and instant values in one shard task.
Keep sorted reads for consumers that depend on order. For an eligible
unsorted selection, avoid building a sorting index solely to discard it.
Sparse rows can still materialize their own labels. A native float cursor
fills caller-owned scratch in bounded blocks. The reader must finish before
the query releases the underlying sample storage.

Some range expressions can stream float windows or binary operations
without creating a complete temporary vector for each step. These paths
check the shape, order and sample budget before committing to a result.
Histogram or unsupported inputs keep the general evaluator. The engine
still charges logical intermediate samples and observes cancellation.

## Reducing rates without a temporary vector

In `max by (pod) (rate(cpu_total[5m]))`, each time series needs independent
reset detection and extrapolation. Taking a maximum before computing the
rates can hide a reset and change the result. The evaluator reads the
current window of each eligible float series, computes its own rate, then
passes that value directly to the maximum for its group.

The storage interfaces give different iteration guarantees. The existing
ordered sum merges sorted shard fronts. A maximum using `RangeFloatBatchSet`
visits the batches in their ordinary concatenation order. Its plan has a
separate mode. The first live input determines a group's position, including
when earlier series are stale or have too few points. A NaN incumbent yields
to the next value. Ties keep the earlier value, including signed zero.
An empty reduction keeps the ordinary nil vector. The logical rate vector
still counts towards sample limits, statistics and peak accounting.

The evaluator verifies the domain, shard boundaries and all series IDs on
reuse. A selector with unordered points, unsupported storage, possible
non-counter annotations, or duplicate label hashes after name removal falls
back before the regular cursor is consumed. Delayed name removal, unsupported
call shapes and histogram inputs retain their original evaluation paths.
The checks preserve warnings and duplicate-label errors, even when the
error depends on which counters have enough live points.

## Reusing intermediate grouping

The input to the outer sum in
`sum by (pod) (max by (pod, core) (rate(cpu_total[5m])))` is a computed
vector with no storage IDs. A plan for that input owns the packed label
bytes, every row's end offset, the group indexes and projected labels.
A nil storage domain distinguishes it from selector plans. Endpoint
hashes select a candidate. The evaluator compares every byte and boundary
in order before reusing a partition. Changes to values, timestamps and
drop flags are read from the current input.

The plan shares the original bounded LRU. A miss can populate a private
plan during ordinary aggregation. Publication follows the last update.
Eviction never recycles data held by a reader. Inputs outside 1,024 to
32,768 rows, empty grouping lists, unsupported label representations and
oversized inputs skip retention. Input label data is limited to 2 MiB
and a quarter of the cache budget. Projected keys, builder chunks and
slice capacity contribute to the final charge. Selector hit counters
continue to describe the selector path only.

## Background writes and memory ownership

A head record owns its snapshot files before the builder publishes the
head. This covers the gap between creating the catalog record and updating
the live proxy. A failed build releases the reservation. A successful build
transfers it to the head and releases it after closing the shards. Recovery
uses the same ownership contract. During unloading, a shared bit buffer
must remain readable until the last reader releases it. Rewinding its
writer releases the writer's reference without clearing the reader's data.

The postings intersection can seek past disjoint candidate intervals.
It preserves the sorted first-match contract, and iterator errors must
still reach the caller. Recording rules can reserve appender capacity for
large float results. The appender owns the label blocks through native
presharding. A compressed response detaches its destination before the
HTTP layer returns a successful gzip writer to a pool of at most eight
idle writers. Failed streams are discarded.

## Automatic scrape processing

The server makes two decisions for each response. They are independent of
the configured target count. A thousand small, staggered requests can
require less concurrent work than a few large responses arriving together.

* The manager estimates the next decompressed body from the previous
  successful non-empty read on this target. For sizes starting at 256 KiB,
  allow the larger of 32 KiB and 1/32 of the body as growth space, then
  round up to 128 KiB. If the result fits in 8 MiB, use a matching buffer
  from a shared free list. The first read, smaller bodies and oversize
  requests use the regular pool. The free list can retain at most 24 MiB
  per manager across all jobs and reloads. Active responses and the
  regular pool are outside this budget. If the sizes change and the list
  lacks space, a miss retires the oldest spare allocation. Repeated reads
  can then populate the list with buffers that fit the new responses.
* For Prometheus text responses of at least 64 KiB, an available slot
  lets the parser use an ordinary cgo call. Go can schedule other work
  while C++ parses the body. If all slots are occupied, the caller parses
  inline immediately. Both paths use the same native parser. Small
  responses, OpenMetrics and remote write keep their existing paths.

The process sizes its automatic pool of cgo slots on the first parser
call after startup. It allows one scheduled call for each four logical
processors available to Go, rounding up and capping the result at 64.
For instance, GOMAXPROCS=7 allows two calls. This limits the extra threads
used by the scheduled path. It leaves concurrent HTTP requests and inline
parsing unrestricted. The budget stays fixed until restart. Slot usage
adapts to actual overlap with each large response.

An explicitly configured scrape limit holds a permit from before the
HTTP request through append and reporting. Waiting for that permit
precedes the HTTP timeout and is excluded from `scrape_duration_seconds`.
Waiting for an explicit parser limit happens after the body arrives and
counts toward that duration.

The pinned payload can outlive that slot because native labels and metadata may point
into it. The next parse or close drops the old views before unpinning the
body. Remote write similarly releases its native decoder after all shard
users finish, including on early return. The HA tracker owns copies of
the cluster and replica strings.

## Optional startup controls

These environment variables are separate from `PROMPP_FEATURES`. Change
them at process startup. An unset parser setting selects automatic mode.
The other controls are disabled when absent or zero.
The example values describe a large synthetic workload. Size them for the
deployment and watch memory use and scrape intervals.

| Variable | Example | Effect and trade-off |
| --- | ---: | --- |
| `PROMPP_HEAD_EXPECTED_SERIES` | 22000000 | Divide an unsigned 32-bit total across shards, rounding up. Preallocate ID indexes on new heads. Oversizing consumes memory during head overlap. |
| `PROMPP_SCRAPE_MAX_INFLIGHT` | 48 | Set a positive per-manager cap on concurrent scrapes. A low cap can delay scrapes and skip target ticks. |
| `PROMPP_SCRAPE_PARSE_WORKERS` | 2 | Unset, empty or `auto` uses non-blocking selection. A number from 1 through 64 sets a strict limit and queues excess large parses. Zero or an invalid value uses inline parsing only. |
| `PROMPP_HEAD_READ_LANE` | 0 | Set to 1 to add one dedicated reader per shard. It can reduce queueing behind writes but can serialize expensive reads. |

An invalid series estimate fails head construction before a new record
is created. An invalid scrape cap fails manager initialization. Check
`prompp_scrape_waiting`, `prompp_scrape_queue_wait_seconds` and target
intervals when tuning admission. Check the number of samples per target
as well. A delayed scrape can miss a tick without reporting a failure. In plans mode monitor
`prompp_instant_plan_hits_total`, `prompp_instant_plan_misses_total` and
`prompp_instant_plan_bytes`. These counters describe selection reuse.
They do not measure cached answers.

## Validation

Build the matching C++ bridge before running the Go tests. From the repository root, run

```sh
make -C pp/entrypoint install compilation_mode=opt
go test -count=1 -tags netgo,osusergo,stringlabels ./promql ./pp/go/storage/querier ./pp-pkg/scrape
go test -count=1 -tags netgo,osusergo,stringlabels ./pp-pkg/rules ./pp/go/cppbridge ./tsdb/index
go test -race -count=1 -tags netgo,osusergo,stringlabels -run 'TestInstant|TestRangeFloatBatch|TestOrdered' ./promql
```

The evaluator tests compare ordinary series with batch execution, including
empty and stale windows, resets, offsets, name conflicts and sample limits.
Grouping tests check cold and warm reductions, replacement during parallel
reads, and equal concatenated bytes with different row boundaries. A cached
vector reduction must preserve the bits of the uncached vector calculation.
The matrix reference also checks the numerical result. For arithmetic NaNs
from sums or averages, different generated instructions can propagate
different quiet NaN payloads. The tests distinguish those from stale markers.
