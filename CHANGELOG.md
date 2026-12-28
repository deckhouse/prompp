# Changelog

## v0.8.22 / 2026-12-28

### Features
1. **`prompptool head-log` prints the head catalog.** The new subcommand lists the heads of `head.log` with their creation time, status and corruption mark; `-t` adds totals by status, `-d` includes deleted heads and `-r` prints the raw records. The file is opened read-only, so the command is safe next to a running server (#636).
2. **Block files can be marked cold to lower the container working set.** With `PROMPP_FEATURES=enable_madvise_cold[=interval]` (default `1m`, minimum `10s`), Prom++ periodically calls `madvise(MADV_COLD)` on the mapped index and chunk files of blocks. The pages stay in the page cache and readahead keeps working, but they no longer count in `container_memory_working_set_bytes`. It needs Linux 5.4 or newer; on an older kernel one warning is logged and nothing starts. Without the feature option nothing changes (#641).

### Fixes
1. **Relabeling no longer loses or duplicates series of a request.** The second relabeling pass could start from the wrong series. A remote write request with several samples in one time series could then silently lose the first new series of a shard, with a success response to the sender. A scrape with dropped series or with target labels on a head with several shards could write duplicate samples to the WAL and inflate `scrape_samples_post_metric_relabeling` and the sample limit count (#647).
2. **Series with duplicate label names are no longer stored.** A Remote Write request skips each series that repeats a label name, including a second `__name__` and a repeat with an empty value, and writes the other series of the request, as upstream Prometheus does; the skipped series are counted in `prompp_remote_write_duplicate_label_name_series_skipped_total`. A Prometheus or OpenMetrics scrape that repeats a label name with non-empty values, including a second `__name__`, fails with an error (#611).
3. **Remote write counts failed and retried samples as upstream Prometheus does.** `prometheus_remote_storage_samples_failed_total` now counts only samples that are dropped after a non-recoverable answer (4xx except 429, 3xx) and no longer grows on recoverable errors; those are counted in `prometheus_remote_storage_samples_retried_total`. Delivered messages are no longer counted again in `bytes_total` and `samples_retried_total` on each retry. An alert on `samples_failed_total` stops firing during a receiver outage with 5xx answers and starts firing on rejected data. A send that is cancelled at shutdown or reconfiguration counts in neither counter (#637).
4. **Head queries release native memory when the querier closes.** The buffers of a query and of a streamed remote read are freed at `Close` instead of at a later garbage collection, and an iterator that is used after `Close` stops instead of reading freed memory (#614).
5. **A damaged record in a version 1 `head.log` no longer crashes the start.** The catalog logs the error and drops the damaged tail, as it already does for a truncated log (#636).
6. **Dependency security updates.** Updated the web UI package `sanitize-html` to 2.18.2 (GHSA-8g6g-w2rq-xcmc) and its dependency `domutils` to 4.1.2 (GHSA-pvqx-4ghw-x6gp, GHSA-67qx-9g9r-35qr); the production npm audit reports no known vulnerabilities. The direct requirement on `github.com/grpc-ecosystem/grpc-gateway` v1 is replaced by v2 2.29.0 in `go.mod` (GHSA-6gx8-r37x-4vw8, #645); the package is used only by code generation tools and is absent from the shipped binaries. `golang.org/x/net` is updated to v0.64.0 in the `remote_storage` example and the block converter tool (GO-2026-7052, GO-2026-7051, #644). The two AWS S3 Crypto SDK advisories (GO-2022-0646 and GO-2022-0635) remain covered by the existing VEX exclusions because the affected package is absent from the shipped binaries.

### Performance
1. **Head queries build series labels in batches.** Labels of range and chunk queries, and of instant queries with `PROMPP_FEATURES=enable_instant_query_feature`, are serialized in batches of up to 64 series and 16 KiB instead of one call and one buffer for each series, and the references of a shard's series are fetched in one call. In the benchmark of the pull request, sorted iteration over sparse range results used 42% less CPU. With `enable_instant_query_feature`, a full `/api/v1/series` request made about 90% fewer Go allocations in the benchmark, `/api/v1/series` with `limit` builds labels for at most `limit` series of each shard, and a failed instant read of the head is returned as a query error. A failure of label serialization is now returned as a query error on each path (#629, #633).
2. **Compaction of persisted blocks uses less CPU.** Vertical merges skip heap updates for consecutive non-overlapping chunks and reuse their iterators, and the index writer builds postings in batches twice as large: about 8% less CPU for a full compaction of three 6-hour blocks, for about 12 MiB more peak Go heap. The on-disk format is unchanged (#620, #623).

## v0.8.21 / 2026-12-19

### Features
1. **Range queries can be split by block bounds on request.** With `PROMPP_FEATURES=enable_query_range_split`, an API range query that carries the `X-PromPP-Query-Split` header is split into sub-ranges near the block bounds, the sub-queries run concurrently and their results are merged into the same response as the unsplit query. Without the feature option the header is ignored and nothing changes (#586).

### Fixes
1. **Unloading series data no longer corrupts memory after an out-of-order merge.** The out-of-order merge could rewrite the chunks of a series between the moment the unload snapshot was taken and the moment it was applied, so the unloader trimmed the wrong chunk: an out-of-bounds read or a memory move of about 4 GB. A series rewritten by the merge is now pinned, like a queried series, and is not unloaded. The `queried_series` bitmap and its metrics are renamed to `pinned_series`; the on-disk file name and format are unchanged (#634).
2. **`promtool test rules` no longer fails depending on the time of day.** The test storage uses a fixed clock, so a wall-clock head rotation cannot discard the samples of a test (#616).
3. **Go updated to 1.26.12.** Both the CI image and the werf build include the fixes for five standard-library advisories in `net/http`, `net/http/httputil` and `mime/multipart` (GO-2026-7052, GO-2026-7051, GO-2026-7049, GO-2026-7039 and GO-2026-7037). The Go base images move from Alpine 3.23 to Alpine 3.24, because Go 1.26.12 is not published for Alpine 3.23.
4. **Dependency security updates.** Updated `golang.org/x/net` to v0.64.0 (GO-2026-7052, GO-2026-7051) with `golang.org/x/crypto` v0.60.0, and the web UI package `http-proxy-middleware` to 3.0.11 (GHSA-vp89-2qrg-8fwc, GHSA-hvp5-3mrg-q5hg). The production npm audit reports no known vulnerabilities. The two AWS S3 Crypto SDK advisories (GO-2022-0646 and GO-2022-0635) remain covered by the existing VEX exclusions because the affected package is absent from the shipped binaries.

### Performance
1. **Rules evaluate the parsed expression instead of parsing its text on every tick.** Recording and alerting rules clone the parsed AST and take a query tracker slot only while the query runs. An optional cache, `PROMPP_FEATURES=enable_rule_instant_select_cache`, reuses instant selections of the active head within one evaluation phase of a group; a repeated read can then miss samples that arrived after the first read in that phase. In the 0.8 line the cache also needs `enable_instant_query_feature` (#625).
2. **Head queries look up the index in parallel across shards.** Postings intersection and sorting now run in the shard tasks instead of one shard at a time on the request goroutine: median `Select` latency on 200,000 matches across four shards fell by 34% for instant, 18% for range and 34% for chunk queries. The stage metrics report `stage="lss_query"` in place of `stage="lss_query_selector"` (#613).
3. **Head queries use less temporary memory for series IDs.** The querier starts from the smallest positive matcher and filters its series IDs in one buffer (#626).
4. **Compaction of persisted blocks uses less CPU and allocates less.** Symbol lookups use a dense offset table (about 27% less compaction CPU on three 6-hour blocks), non-overlapping blocks skip the chunk heap, the current series is cached during chunk series merges, vertical merges reuse their iterators, and postings batches use direct addressing and reuse the sorted label names. The on-disk format is unchanged (#617, #618, #619, #621, #622, #624).

### Other
1. **Fuzz targets have more seed inputs.** Nine targets for the catalog codecs, XOR chunks, the Prometheus and OpenMetrics parsers, PromQL selectors and the HTTP API run more short, truncated and malformed inputs in a regular `go test` (#627).

## v0.8.20 / 2026-11-26

### Fixes
1. **PromQL selectors with `offset` or `@` use the correct time range.** Queries against the head use each selector's own range, preventing empty results when a query combines selectors evaluated at different times (#594).
2. **Truncated Prometheus and OpenMetrics scrape responses are parsed safely.** The parser stops at the end of the response buffer. A final Prometheus sample or OpenMetrics end marker is still accepted without a trailing newline (#596).
3. **Scrape parsing clears stale data after invalid UTF-8 and keeps metadata available while it is read.** A reused parser discards the previous response on an encoding error, and garbage collection no longer frees the parser while its metadata is in use (#595).
4. **Negative `__sample_limit__` overrides preserve the configured scrape limit.** A negative label value is ignored so the limit configured for the scrape job still applies (#593).
5. **Numeric sample encoding handles extreme values safely.** The encoder checks the range before narrowing a value or calculating an integer delta, avoiding out-of-range conversions and integer overflow (#591).
6. **Go dependency security updates.** Updated OpenTelemetry Go core, SDK and trace to v1.47.0 (#609, #610) and Gorilla WebSocket to v1.5.4-0.20240701034025-d67f41855da4 (GO-2026-6278). The two AWS S3 Crypto SDK advisories (GO-2022-0646 and GO-2022-0635) remain covered by the existing VEX exclusions because the affected package is absent from the shipped binaries.
7. **Web UI dependency security update.** Updated i18next to 26.3.4 to address GHSA-6jcc-5g8w-32mx. The production npm audit reports no known vulnerabilities.

### Performance
1. **Head queries skip sorting when the caller does not require ordered series.** PromQL can read matching series directly from each shard without sorting or merging them by label. Callers that request sorted results still receive them (#600).

## v0.8.19 / 2026-11-12

### Fixes
1. **Heads with distant timestamp outliers no longer exhaust memory when written to disk.** Block writers are created only for intervals that contain samples, and block files are opened only when needed. Blocks starting too far in the future are skipped by default to prevent them from pushing valid history out of retention; `prompptool` can preserve them with `--keep-future-samples` (#584).
2. **Remote read preserves chunk contents and respects response frame limits.** Returned chunks remain valid after the iterator advances or is reused, and remote-read clients now apply the configured `chunked_read_limit` (#583).
3. **Concurrent queries keep a consistent series order during index rebuilds.** Rebuilding the sorting index no longer changes the data retained by an ongoing query, including when the rebuilt index becomes empty (#587).
4. **Go updated to 1.26.11.** Both the CI image and the werf build include the fix for GO-2026-6859, an HTTP/1 server crash caused by a header race involving `MaxBytesReader`.
5. **Dependency security updates.** Updated `github.com/klauspost/compress` to v1.20.2 (#581), `golang.org/x/crypto` to v0.59.0 with compatible `golang.org/x/*` dependencies, and the web UI packages `sanitize-html` to 2.18.1 (#576) and `follow-redirects` to 1.16.3. The production npm audit reports no known vulnerabilities. The AWS S3 Crypto advisories GO-2022-0646 and GO-2022-0635 remain inapplicable: Prom++ uses the AWS SDK only for service discovery, and its VEX records this exclusion.

### Enhancements
1. **Head catalog recovery and format migration are safer.** Damaged v3 records can be recovered without discarding healthy heads, unavailable head metadata is retained for recovery at the next startup, and compaction and migration preserve a durable catalog snapshot. Remote write skips heads without WAL shards (#554).
2. **A slow Alertmanager no longer delays notifications to healthy instances.** Each Alertmanager has its own queue and send loop; unchanged configurations retain their queues across reloads. `prometheus_notifications_dropped_total` and `prometheus_notifications_queue_length` now have an `alertmanager` label, and `prometheus_notifications_successfully_sent_total` is exported (#572).

## v0.8.18 / 2026-10-30

### Fixes
1. **External labels no longer overwrite existing series labels.** Merging external labels for remote write and WAL replay now preserves the series' own non-empty values, so output relabeling sees the original labels and does not unexpectedly drop or rename series (#552).
2. **C++ stream errors no longer terminate the process during cleanup.** Restoring a stream's exception mask could throw while an I/O error was already being handled, causing termination. Stream cleanup now preserves the original error and stream state without throwing a second exception (#565).
3. **Go updated to 1.26.10**, closing GO-2026-6809 (CVE-2026-111943) in `crypto/x509`: certificate verification now rejects known compromised intermediate certificates. Both the CI image and the werf build pin the new version.
4. **Go network dependencies updated.** `golang.org/x/net` is updated to v0.62.0 together with the related `golang.org/x/*` dependencies, including security fixes (#567).
5. **Federation reads the latest samples from the active head again.** Zero-length queries such as `/federate` requests no longer skip the active head merely because its newest sample predates the query time, fixing empty federation responses introduced by the head time-range optimization (#571).

### Performance
1. **Label matching on persisted blocks allocates less memory.** Matching postings offsets are collected compactly before allocating the exact number of iterators, reducing temporary allocations while building query results (#555).

## v0.8.17 / 2026-10-21

### Features
1. **Head query latency can now be broken down by stage.** Instant and range `Select`, `ChunkQuerier` and label names / values queries report per-stage duration and execution counters (`prompp_querier_query_stage_*`) — semaphore wait, LSS lookup, `DataStorage` query, remaining data-load wait and result construction — together with the maximum synchronous call duration across shards (`prompp_querier_query_shard_stage_*`). The labels are fixed (`source`, `operation`, `stage`), bounding cardinality at 188 series. The stage metrics are off by default and enabled with `PROMPP_FEATURES=enable_query_stage_metrics`; the existing `prompp_querier_query_*_duration` histograms keep their names, labels and buckets, now include resource cleanup and semaphore release, and record fractional microseconds (#543).
2. **`label_replace` results are memoized.** Rules and dashboards repeat the same `label_replace` over the same series, and every evaluation used to recompile the regexp and rebuild every labelset. The engine now keeps two bounded LRU caches — result labelsets (keyed by the arguments, the source value and the hash of the source labelset) and compiled regexps — shared by all evaluators, including subqueries. Capacities are set with `PROMPP_FEATURES=label_replace_cache_size=N,label_replace_regex_cache_size=M` (`0` or absent keeps the defaults of 65536 and 128, a negative value turns a cache off); hits, misses, evictions and entries are reported as `prometheus_engine_label_replace_cache_*` (#537).

### Fixes
1. **A failed C++ allocation throws `std::bad_alloc` again.** The jemalloc patch from the GCC 16 migration constructed a `std::bad_alloc` temporary instead of throwing it, so a throwing `operator new` returned `nullptr` on OOM and the failure surfaced later as a null dereference far from the cause (#539).
2. **Setting the pending shrink boundary during rotation no longer holds a P.** The call removes hidden series and rebuilds indexes, taking hundreds of milliseconds; it went through fastcgo, which keeps the P for the whole call and delays Go scheduling and GC stop-the-world coordination. It is now a regular cgo call (#547).
3. **A truncated TSDB chunk now ends with EOF instead of a mis-decoded sample.** The bitstream reader reported a refill as successful even when fewer bits than requested were left, so the last float of a truncated chunk could be returned as a valid sample (#549).

### Performance
1. **The active head is skipped for queries outside its time range.** Head time bounds are now maintained incrementally on append, so the active head's interval is accurate without rescanning the data storage, and the range check applies to it too; it also gained its missing half — a head whose data starts after the query range is no longer queried. When the bounds do need to be computed (WAL load, rotation), they come from the shared timestamp sequences instead of a pass over every series: about 1.2 ms → 7 µs on a 200k-series head (#541, #544).
2. **PromQL vector matching is cheaper in range queries.** Seven upstream engine optimizations were backported: numeric matching signatures instead of string keys, buffers and result sets reused across steps, `labels.Builder` reset only on cache misses, and fewer step-invariant and parenthesis wrappers. On 1,000 series × 120 steps one-to-one joins are 26% faster, `group_left` 28% and `or` 36%, with 10–89% fewer bytes allocated (#545).
3. **Persisted-block reads spend less CPU on XOR decoding and postings.** Upstream fast paths decode regular timestamps, unchanged values and reused XOR windows directly from the bit buffer, and postings intersections skip redundant `Seek` calls: intersections are 30–36% faster and `sum by(job)` over constant and counter data 8–20% faster, while gauge aggregation is about 2–3% slower (#546).
4. **Inverse label matchers on persisted blocks traverse postings directly.** `label!=""`, `label=""` and similar selectors no longer enumerate label values and look up their postings one by one: postings construction is about 27% faster and a selective `Select` up to 25% faster, at the cost of more allocated bytes for broad negative regexps (#550).

### Other
1. **The preallocated v3 catalog log layout is in place, without changing the production format.** The new file has two journal regions and two CRC-protected header slots, restores the append position after a crash and rejects corrupted headers without overwriting the file. Production keeps writing v2; switching journals on compaction and writing v3 will follow (#540).

## v0.8.16 / 2026-10-09

### Features
1. **Append and WAL latency can now be broken down by stage.** New low-overhead counters report the duration and execution count of caller-side append stages (`prompp_head_append_stage_*`), the maximum duration across shards (`prompp_head_append_shard_stage_*`), and WAL operations (`prompp_shard_wal_stage_*`). The metrics distinguish semaphore waits, relabeling and cache hits or misses, data-storage writes, WAL writes, commits, flushes and syncs without adding a `shard_id` label (#529).
2. **Previously unattributed relabeling and label-storage memory is now visible.** `prompp_scrape_relabeling_caches_bytes` reports scrape and report-state mapping caches per scrape job, with memoized C++ measurements to avoid a cgo call on every steady-state scrape. `prompp_head_cgo_memory_bytes` now reports the ingestion-only input LSS under `allocator="input_lss"`; `allocator="main_lss"` contains only the target LSS, so their sum preserves the previous total (#533).

### Fixes
1. **Persisting a head can no longer read a stale chunk iterator after loading the next batch.** The recoder used to position the next batch before `Loader::load_finalize` could replace a finalized chunk, leaving cached pointers to freed memory. Depending on allocator reuse this caused a crash in `ChunkRecoderIterator`, wrote overlapping chunks that later failed compaction, or skipped a batch that appeared empty before loading. The iterator is now positioned only after the batch has been loaded (#531).
2. **Compaction safely treats empty input and an all-corrupted input set as a no-op.** Both the upstream TSDB compactor path and the Prom++ lcompactor path now return no block instead of dereferencing an empty meta list, panicking, or attempting to write a bogus block. Corrupted blocks remain marked and are excluded from the next plan, so the compaction loop terminates normally (#532, #534).
3. **Two C++ undefined-behaviour paths were hardened.** The WAL timestamp encoding heuristic now uses guarded unsigned arithmetic instead of underflowing, and jemalloc's slab-bitmap exhaustion path aborts on the violated allocator invariant instead of retrying an allocation through an out-of-bounds bitmap access (#535).
4. **Go updated to 1.26.9**, closing the twelve standard-library advisories `govulncheck` reports as reachable against the 1.26.8 toolchain the previous release was built with: in `net/http`, HTTP/2 server memory exhaustion through declared `Trailer` fields (GO-2026-6603), HTTP/1 client connection desynchronization after a rejected `CONNECT` (GO-2026-6605), an unbounded `Range` header parse (GO-2026-6609), the HTTP/2 transport accepting malformed framing headers (GO-2026-6610), CPU exhaustion from repeated initial window changes (GO-2026-6611), a double connection-level flow-control refund on reset streams (GO-2026-6612), HTTP/1 server desynchronization after a 2xx `CONNECT` response (GO-2026-6613) and an HPACK encoder race crashing the HTTP/2 server (GO-2026-6617); a memory-limit bypass parsing MIME headers in `net/textproto` and `mime/multipart` (GO-2026-6608); malformed ECH outer extension references in `crypto/tls` (GO-2026-6607); and two JavaScript context-tracking errors in `html/template`, both reachable through the template expander and the web handlers (GO-2026-6599, GO-2026-6600). The thirteenth advisory of this release, `os.Root.Mkdir` following junctions out of the root (GO-2026-6604), is Windows-only and does not apply to the shipped builds. Both the CI image and the werf build pin the new version.
5. **`golang.org/x/net` updated to v0.60.0**, together with the compatible `x/crypto` v0.57.0, `x/mod` v0.41.0, `x/sync` v0.23.0, `x/sys` v0.48.0, `x/term` v0.46.0 and `x/text` v0.42.0. Five of the HTTP/2 defects above also live in `x/net/http2` (GO-2026-6603, GO-2026-6610, GO-2026-6611, GO-2026-6612, GO-2026-6617), and that package is linked into the binaries through `prometheus/common/config`, which configures the HTTP/2 transport of every scrape and remote-write client (#536).
6. **`source-map-js` updated to 1.2.2 in the web UI**, closing GHSA-68fv-2mgg-jv7q — indexed source-map section offsets are read without validation, so a crafted map can stall the event loop. It reaches the shipped UI through `sanitize-html` → `postcss`. The `braces` advisory GHSA-vfj7-8cjw-p6xm has no fixed release and is reachable only through the `sass` compiler and the dev-server proxy, neither of which ends up in the embedded bundle, so it is left in place.

### Performance
1. **WAL v2 commits only the shard whose segment reached its size limit.** Cold shards are no longer forced to emit small segments and perform `write`/`fsync` work whenever a busy shard fills up. WAL v1 retains the commit-all behaviour. The v2 loader now accepts uneven shard segment counts and validates the global segment-ID sequence, including a missing ID 0 and empty shards. A head keeps the behaviour of the format stored on disk when the feature flag changes. Downgrading below this release with WAL v2 enabled is not supported: older versions can mark a head with uneven shard files read-only (#524).
2. **Identical timestamp sequences are shared inside `DataStorage`.** The timestamp encoder is replaced by a reference-counted sequence dictionary, so series with the same timestamp progression reuse one encoded stream instead of keeping duplicate timestamp state and finalized streams. Chunk lifecycle, serialization and memory accounting now operate on the shared sequence IDs (#530).

### Other
1. **The first part of the head catalog v3 codec is in place, without changing the production on-disk format.** The new codec supports per-record field presence, protobuf payloads and CRC32C-framed records; v1 and v2 codecs were split into explicit implementations. Production and `prompptool` continue to write v2, so rollback remains safe. Runtime retention decisions can now use a head's actual `maxt` after rotation or persistence, falling back to `createdAt` after a v2 restart (#528).

## v0.8.15 / 2026-10-01

### Features
1. **Head IDs are now generated as UUIDv7.** `catalog.DefaultIDGenerator` returns a UUIDv7 instead of a random UUIDv4, falling back to v4 if generation fails. A UUIDv7 starts with a millisecond timestamp, so head directories and catalog records now sort lexicographically in creation order, which makes reading the data directory and debugging much easier. The format is unchanged (RFC 4122, 36 characters), so existing heads, catalog records and log files need no migration (#519).
2. **Prom++ can now report that it is running with a feature set other than the expected one.** The new optional `PROMPP_FEATURES_DEFAULT` environment variable holds the expected set; at startup it is compared with `PROMPP_FEATURES` and the result is exposed as the `prompp_features_differ_from_default` gauge — `1` when they differ, `0` when they match — registered only when the variable is set. A mismatch is also logged at warn level with `added` / `removed` / `changed` fields, so it is clear what exactly drifted. The comparison ignores order, whitespace and empty tokens and compares values by meaning: `default_sample_age_limit=60m` equals `=1h`, `head_read_concurrency` equals `head_read_concurrency=1` (#523).

### Fixes
1. **A scrape target serving a malformed native histogram over protobuf could crash Prom++.** `ProtobufParser.Histogram()` calls `Compact(0)` before anything validates the payload, and `compactBuckets` assumed the span lengths add up to the bucket count — a histogram with buckets behind only zero-length spans walked past the end of the span slice and panicked (found by `FuzzParseProtobuf`). Compaction is now skipped whenever the spans don't cover exactly as many buckets as the histogram has, and the histogram goes on to `Validate()`, which rejects it with `ErrHistogramSpansBucketsMismatch`; nothing is dropped or rewritten silently. Upstream Prometheus guards only the case where every span is zero-length (#520).
2. **A `head.log` migration would have wiped the catalog.** `createSwapFile` opened the swap file `O_WRONLY`, but after a migration or a compaction that file becomes the working `FileLog` and has to be readable too: `catalog.sync` read right after `NewFileLog`, got `bad file descriptor`, concluded the log was corrupted and overwrote `head.log` with an empty one — losing the active head, the rotated heads not yet persisted and the remote write positions. It never fired in production, because the log is opened as V2 and no migration takes place, but it blocked moving `head.log` to V3 (#518).
3. **`moment` updated to 2.31.0 in the web UI**, closing GHSA-4p3w-j4w9-5jqw — a path traversal through a crafted non-string locale name.

### Performance
1. **A rotated head no longer carries its ingestion lookup structures until retention.** They are released in two stages, each at the earliest safe point. On rotation, once the old head is read-only, the label set → ls id hash set and the relabeler input LSS are freed: only relabeling on the active head and the shrink during the added-series copy need them, and both are finished by then. After a successful persist, the sorted ls id set is freed as well — it has to survive until the block is written, because `ChunkRecoder` and `RevertableLoader` iterate it, and it is kept for the retry if the persist or the status update fails. Rotated heads loaded from disk on restart skip the rotator but still free both. These structures cost several bytes per series per LSS and used to stay allocated while the new active head was already growing, so this lowers both the peak right after rotation and the steady-state memory of every rotated head (#522, #527).
2. **Rotation no longer makes the first commit of the new head expensive.** The first WAL segment of a new head holds the label sets of every series copied from the old head, so finalizing it costs far more than a regular commit — and it used to happen on the first `Commit` of the already active head, through fastcgo (which occupies the P for the whole call, blocking the Go scheduler and delaying GC stop-the-world) while holding the WAL encoder lock and the LSS read lock, i.e. blocking both the ingest path and new series. That segment is now committed, flushed and synced for every shard right after the added series are copied, before the new head goes live, through a regular cgo call that releases the P. Shards run concurrently, up to `GOMAXPROCS` at a time; a failure is logged and rotation continues. Rotation itself takes longer as a result, while the old head keeps accepting writes. The new `prompp_rotator_head_wal_encoder_long_finalize_duration_nanoseconds` metric reports the longest such call (#525).
3. **Encoding became about 10% faster.** The combined Gorilla path is gone from `DataStorage` — every encoder now keeps timestamps and values in separate streams. The Gorilla codec itself stays and is still used elsewhere. The `prompp_data_storage_gorilla_count` metric is removed along with the path (#515).
4. **Rebuilding the sorting index no longer scans the whole B-tree.** The maximum ls id used to be found by walking the tree; the bound now comes from `QueryableEncodingBimap`, which already knows it as `next_item_index()`. Build, rebuild and sort take an exclusive ls id bound, so the index size always matches the id space that `update()` appends to (#516).

## v0.8.14 / 2026-09-19

### Fixes
1. **Go updated to 1.26.8**, closing the seven standard-library advisories `govulncheck` reported against the 1.26.5 toolchain the release was built with: quadratic `resolvePath` in `net/url` (GO-2026-6218), JavaScript regexp context tracking in `html/template` (GO-2026-6091), unbounded post-handshake messages in `crypto/tls` (GO-2026-6090), `ReadHeaderTimeout` not applied to the unencrypted HTTP/2 check in `net/http` (GO-2026-6089), missing recursion depth guards in `encoding/xml` (GO-2026-6088) and `encoding/asn1` (GO-2026-5972), and a panic when parsing an invalid SVCB or HTTPS DNS record (GO-2026-5942). Both the CI image and the werf build pin the new version.
2. **`sanitize-html` updated to 2.17.7 in the web UI**, picking up the fix for GHSA-g8qq-57p8-ggw5 — a stored XSS where an SVG SMIL URI-list attribute could bypass the scheme policy. The release requires Node 22.12 or newer, so the build toolchain moved from Node 20 to Node 22.

### Other
1. **Two stale pins that broke every from-scratch build of the CI image were fixed.** The MinIO client install is gone: MinIO archived the open-source `mc` client and retired its download endpoint, which now answers `410 Gone`. Nothing in the repository ever invoked `mcli` — it was only there to fetch performance-test data by hand. And `re2c` is now pinned to `4.6-1`: the previous pin `4.5.1-1` no longer exists in Debian sid, so apt failed the whole layer. `re2c` only generates the text-parser tokenizers, which are committed and regenerated by hand, so the pin does not affect the shipped binaries.
2. **Two advisories are now recorded as not applicable in `known_vulnerabilities.vex`.** The AWS S3 Crypto SDK issues GO-2022-0646 (CBC padding oracle) and GO-2022-0635 (in-band key negotiation) have no fixed version, and scanners match them on the `aws-sdk-go` module version alone. Prom++ uses that module only for service discovery — `service/ec2` and `service/lightsail` — so no S3 or client-side-encryption code is linked into the shipped binaries.

## v0.8.13 / 2026-09-18

### Features
1. **Series carrying a label set but no samples are now rejected while the protobuf is parsed.** The check already existed, but only fired later, when the series was added to the LSS during relabeling — a much heavier operation that takes locks and does extra bookkeeping for input that was going to be rejected anyway. `read_timeseries_label_set` / `Protobuf::parse_timeseries` now throw right away instead. The new opt-in `PROMPP_FEATURES=enable_skip_no_samples_series` flag silently skips such series instead of erroring, for clients known to send them legitimately (#506).
2. **The WAL V2 segment format can now actually be turned on.** The format (per-segment embedded ID, decoded by `loadSegmentsV2`) already existed, but `createShardOnDisk` always wrote V1 regardless: the `enable_wal_writer_v2` `PROMPP_FEATURES` flag had nothing wired to it. Shard WAL headers and segments now go through a pair of process-global switches that `EnableWalWriterV2()` flips together, so the segment encoding and the header version tag stay consistent and replay picks the matching decoder (#510).

### Fixes
1. **Finalized chunks leaked when jemalloc arenas were enabled.** `FinalizedChunkList` took no `Reallocator` and always allocated through plain `malloc`/`free`, bypassing the arena, so the finalized chunks of a `DataStorage` with arenas enabled were never freed when it was destroyed. It now takes a `Reallocator`, matching `OutdatedChunk` (#508).
2. **Series still receiving samples over remote write could be pruned from the LSS as inactive.** On the read-only transition path (`input_transition_relabeling_only_read`) a series found in the target LSS was not marked active, and the active-series bitset was not resized after an LSS copy, so a later prune before the fixed state could drop series that were in fact live. The path now marks found series active atomically, the copier resizes the bitset, and `prune_hidden_series_before_fixed_state` bounds itself by the next item index instead of the bitset size (#495).
3. **LSS reallocations were lost when relabeling returned an error.** The `prompp_prometheus_per_goroutine_relabeler_*` bridge functions computed `build_deferred_indexes()` and `target_lss_has_reallocations` only on the success path inside the `try`, and the appender skipped `LSSResetSnapshot()` whenever relabeling failed. Since allocations can happen before relabeling aborts, this left the head's allocated-memory tracking and LSS snapshot out of sync with an LSS that had actually grown. Both now run unconditionally (#504).
4. **Dependency security updates.** Bumped `google.golang.org/grpc` to v1.83.2, picking up the fix for CVE-2026-84445 — a request missing both the `:authority` and `Host` headers panics an xDS gRPC server, taking the whole process down (#502). The OpenTelemetry modules (`otel`, `otel/sdk`, `otel/trace` and the three `otlptrace` exporters) moved to v1.45.0 (#511, #512, #513, #514); the SDK builds its resource against semconv 1.43, so `tracing.go` was moved off semconv 1.41 — otherwise `resource.New` refuses to merge the two schema URLs and no tracer provider can be installed.

### Other
1. **`inline __attribute__((always_inline))` replaced with the `PROMPP_ALWAYS_INLINE` macro** throughout the C++ core (#496).
2. **The web UI Jest suites are green again.** `@codemirror/state` 6.5.x pulls in `@marijn/find-cluster-break`, whose package `main` is ESM-only, which aborted every `codemirror-promql` suite under Jest; it is now mapped to the shipped CommonJS build. The legacy `react-app` — whose enzyme 3.11 stack is incompatible with current `cheerio` — was dropped from `make ui-test`, mirroring upstream; it is still built and linted. A `ui-tests` CI job runs the module suites (#469).

## v0.8.12 / 2026-09-07

### Fixes
1. **`ChunkSeriesSet` could return a bogus series once the chunk recoder ran out of data.** `nextChunk` didn't check the series id on the chunk it got back from `RecodeNextChunk`; when the recoder returned `cppbridge.InvalidSeriesId`, iteration kept going and built a series from that invalid id instead of stopping. `nextChunk` now returns early on an invalid series id (#500).
2. **Remote-write config reload could miss a rotated secret.** Destination configs were compared by marshaling both to YAML and diffing the bytes, but Prometheus's `Secret` type redacts its value on YAML marshal, so two configs differing only by an authorization token/credential always marshaled identically and reload skipped restarting the destination — leaving it sending with the old, now-invalid credential. Comparison now uses `reflect.DeepEqual` on the parsed config instead (#494).
3. **The jemalloc profiling endpoint could be hit concurrently, and stayed reachable even when profiling wasn't enabled.** `/debug/jemalloc` now serializes requests behind a semaphore and returns `404` unless the binary was actually started with `MALLOC_CONF=prof:true,prof_active:true` (#493).
4. **A race between closing and triggering the head-rotation mediator could panic with "send on closed channel".** `Trigger`/`TriggerWithResetTimer` now check a closed flag under a lock before sending, so a shutdown racing with a rotation trigger is a no-op instead of a crash (#498).
5. **Dependency security updates.** Bumped `google.golang.org/grpc` to v1.83.1 and `go.opentelemetry.io/otel/sdk` to v1.44.0 (#491), and `golang.org/x/crypto` to v0.56.0 (#490).

### Other
1. **The experimental `pp_protocol` remote-write WebSocket/refill endpoints are temporarily disabled**, returning `404` instead of forwarding to the handler, while the protocol gets further work (#492).

## v0.8.11 / 2026-08-27

### Fixes
1. **`MADV_RANDOM` on block mmaps is now opt-in.** v0.8.9 (#427) unconditionally called `madvise(MADV_RANDOM)` on every block index/chunk mmap to shrink the page-cache footprint, but disabling kernel readahead can raise disk IOPS on some storage backends. The advise is now gated behind `PROMPP_FEATURES=enable_madvise_random` and off by default (#489).

### Enhancements
1. **Scraper validates UTF-8 over the whole scrape body by default.** The Prometheus/OpenMetrics text scraper previously ran `simdutf` validation per token (metric names, label names/values, `HELP` text), silently skipping comments and other bytes it didn't tokenize. Parsing now validates the entire input buffer up front, catching invalid UTF-8 anywhere in the payload; the old per-token behavior can be restored with `PROMPP_FEATURES=disable_scraper_full_utf8` (#482).

## v0.8.10 / 2026-08-21

### Fixes
1. **Snapshot iteration could read past the label set values table.** `label_sets_values_view` indexed `symbols_tables_` by key id without checking that a values table existed for it, and outside asan/unit-test builds a label name registered after a snapshot was taken could reuse over-allocated memory instead of triggering a reallocation, so the snapshot ended up reporting more keys than it had values tables. In production this crashed the Persistener while it wrote a block index, reading past the end of a values-table vector. The view now remembers the values-table count at creation time and stops traversal there (#485).
2. **Freeing an already-finalized timestamp stream state could crash or corrupt memory.** `State::stream_data` is a union holding either an open bit sequence or, once finalized, a `finalized_stream_id`; `free_memory()` cleared it unconditionally instead of checking `is_finalized()` like the destructor does. Freeing a state finalized earlier — e.g. by `ChunkFinalizer::finalize` or by another series dropping a shared reference — reinterpreted the id as a `SharedPtr` and crashed or freed a bogus pointer through jemalloc, surfacing as a SIGSEGV inside the cgo bridge. `free_memory()` now checks `is_finalized()` first (#484).
3. **Snug composite view iterators could read past label set/label name set data during a concurrent shrink.** Read-only `LabelNameSet`/`LabelSet` iterators bounded traversal by the raw item count, which could outrun the shared symbol/values data if a shrink resized it concurrently. Iterators now compute a sentinel id bounded by how much of that data is actually present (#479).
4. **Data race on the item count of serialized timestamp and Gorilla streams.** Concurrent access could observe a torn item count read out of a shared pointer. Timestamp and Gorilla stream serialization now carry their item count through a bit-sequence representation that stores it atomically (#473).
5. **Dependency security updates.** Bumped the Go module `golang.org/x/mod` to v0.40.0 (#475) and the web UI package `nanoid` to v3.3.18 (#474), picking up upstream security fixes.

## v0.8.9 / 2026-08-14

### Features
1. **New block-manager compactor (`TCompactor`).** Replaced the block-manager storage scheme's compactor with `TCompactor`, a Thanos-derived compactor with its own grouper and planner. Blocks can now be grouped by time range and segment before scheduling, so blocks from different segments are never combined (#397).
2. **`PROMPP_FEATURES=disable_remote_write_http2`.** Switches every remote-write client to HTTP/1.1 in one place, instead of toggling `enable_http2` per destination — useful when a dead pooled HTTP/2 connection keeps failing requests, or a proxy in front of a receiver mishandles HTTP/2 (#472).

### Enhancements
1. **Remote-write retries are now identifiable on the wire.** Every remote-write POST now carries an `X-Idempotency-Key` (destination + head + segment + message index) that stays stable across retries, and a `Retry-Attempt` header with the real attempt number instead of a hardcoded 0. The failed-send log now also reports the destination URL, attempt number, duration and message size, and a new `connections_total{state="new"|"reused"}` counter tracks HTTP connection reuse (#471).

### Performance
1. **Lower page-cache footprint for block files.** Block index/chunk file mmaps are now advised `MADV_RANDOM`, disabling the kernel's sequential readahead — these files are accessed randomly, so readahead was inflating the container's working set for a long time after restart (#427).

### Fixes
1. **Potential race condition in the series index's atomic shared pointers.** Fixed the ordering of size updates in vector append/erase operations and introduced `AtomicSharedPtrControlBlockWithItemCount` with acquire/release memory ordering for the entrypoint QEB (#466).

## v0.8.7 / 2026-08-07

### Performance
1. **Faster scrape tokenization.** Bumped re2c and regenerated the text tokenizers, speeding up parsing of scraped exposition data (#448).
2. **Lower memory use in the series index querier.** Reworked matcher merging into a dedicated `MatchesMerger`, dropped the redundant `kAllMatchWithExcludes` match status and shrank the series-id sequence snapshot iterator, cutting allocations on queries with many matchers (#457).
3. **Arena allocation is now opt-in per data storage.** With a large number of rule groups (1000+) the process ends up with so many jemalloc arenas that jemalloc itself slows down when working with them. Transaction heads never report `allocated_memory` and have cheap destructors, so arenas bring them no benefit — only that slowdown. `DataStorage` now takes an explicit flag and transaction heads are created without arenas, while long-lived ingestion heads keep using them (#464).
4. **Earlier collection of C++ objects.** The garbage collector for objects allocated in C++ but owned from Go used a single knob for both the moving average and the trigger threshold, which fired at 1.67x the average. The threshold is now a separate 30% headroom over the average, and the average itself is smoother (decay 0.2), so C++ memory is reclaimed noticeably earlier under growing load (#451).

### Fixes
1. **Scrapes larger than 4 GiB were dropped entirely.** The Prometheus/OpenMetrics text scraper stored markup offsets as 32-bit values, so a response over 4 GiB — a `/federate` from an instance federating everything, for example — overflowed them. Everything past that boundary was then resolved from a wrapped position: not only `# TYPE` lines (which surfaced first, as "invalid metric type"), but the metrics themselves, since label and sample offsets are rebased on the same per-metric base offset. The scrape failed to append and nothing was stored. Absolute buffer offsets are now 64-bit, and the markup byte buffer refuses to grow past 4 GiB instead of silently truncating offsets (#465).
2. **Dependency security updates.** Bumped the web UI packages `postcss` to v8.5.23 (#462) and `sanitize-html` to v2.17.6, picking up upstream security fixes (GHSA-vccv-cmxp-4j9h — `javascript:` URIs could pass URI scheme validation via the `action`, `formaction`, `data`, `poster` and `background` attributes).

### Other
1. **Source layout rework.** Entrypoint types and bridge bindings were split into `entrypoint/types/` and `entrypoint/bridge/` (#392), tests were added for the extracted entrypoint types (#393), and unit tests were moved out of `tests/` directories to sit next to the headers they cover (#410). No behaviour change.

## v0.8.6 / 2026-07-31

### Performance
1. **Deterministic release of LSS query result buffers.** Series-id buffers allocated in C for querier results were previously kept alive by series sets and only freed by a Go GC finalizer. Because the real bytes live off the Go heap (jemalloc), finalization lagged and large over-allocated buffers piled up under query load. Series sets now carry the series id inline, so the query result can be closed as soon as construction finishes (#447).
2. **Pooled buffers for WAL segment reads.** `Segment` resize now reuses buffers from a size-class pool instead of allocating a fresh slice on every read, cutting allocation churn when loading WAL segments (#452).

### Fixes
1. **ActiveQueryTracker SIGBUS on sparse query-log files.** Creating the active-queries mmap file via `Truncate` alone left a sparse file on some filesystems, so writes into the mapping could fault with SIGBUS. The file is now explicitly zero-filled (and synced) before mmap (#433).
2. **DataStorage dummy-metrics static initialization race.** When per-`DataStorage` metrics collection was disabled, concurrent construction could race on the shared inline-static dummy metrics page. The dummy is now a function-local static initialized on first use (#455).
3. **Dependency security updates.** Bumped Go modules `github.com/klauspost/compress` to v1.18.7 (#453) and `go.opentelemetry.io/otel` to v1.44.0 (#450), and the web UI `postcss` package to v8.5.18 (#449), picking up upstream security fixes.

## v0.8.5 / 2026-07-23

### Enhancements
1. **Optional DataStorage metrics collection.** The per-`DataStorage` `prompp_data_storage_*` metrics (removed by default in v0.8.3 to fix a page leak) can now be collected again on an opt-in basis: `DataStorage` takes an explicit flag so metrics are gathered only where needed, keeping the default hot path allocation-free (#418).

### Performance
1. **Faster scrape parsing.** Reworked the scraper WAL hashdex encoding/marking, reducing parse and read-parse time (also benefiting from the newer compiler) (#329).
2. **Release transaction snapshot on commit.** `TransactionHead` now resets its LSS snapshot as soon as the transaction is committed instead of holding it, lowering peak memory during ingestion (#422).

### Fixes
1. **CPU flavor detection selected baseline bindings on all CPUs.** `determine_arch_flavor()` called `__builtin_cpu_supports()` without first initializing `__cpu_model`, so the entrypoint could run before libgcc's CPU-detection constructor and every feature check returned 0 — the generic/k8 baseline bindings were always chosen even on modern CPUs (visible as `amd64_k8_*` symbols in profiles). It now calls `__builtin_cpu_init()` before feature detection, so the real CPU flavor is selected (#423).
2. **Use-after-free with detached C++ metrics pages.** Reworked metrics-page iteration around a generation-based wrapper cache with an atomic active/detach handshake, so a page physically freed by `remove_unused_pages()` can no longer be reclaimed while another scrape is still iterating it. Replaces the earlier mitigation with a robust fix (#413).
3. **Dependency security updates.** Bumped Go modules `golang.org/x/text` to v0.39.0 (#430), `golang.org/x/net` to v0.56.0 (#429) and `google.golang.org/grpc` to v1.82.1 (#431), and web UI packages `body-parser` to v1.20.6 (#420), `webpack-dev-server` to v5.2.6 (#421) and `immutable` to v4.3.9 (GHSA-v56q-mh7h-f735, GHSA-xvcm-6775-5m9r), picking up upstream security fixes.

## v0.8.4

### Features
1. **`prompptool persist-head` command.** Added a `persist-head` command that persists a single Prom++ head to TSDB blocks directly by its directory path, without consulting `head.log`. Useful for recovering or persisting an individual (e.g. corrupted or orphaned) head during incident investigation.
2. **Skip writing blocks beyond retention.** The block writer now skips any block-duration quant whose entire time range already falls outside the retention period, instead of writing blocks that would be deleted on the very next retention pass. This avoids wasted disk writes when persisting shards that span far into the past.
3. **jemalloc heap profile over HTTP.** Added a `/debug/jemalloc` endpoint that dumps the C++ core's jemalloc heap profile to a temporary file, streams it back as an attachment, and removes the file afterwards. Requires the process to run with `MALLOC_CONF="prof:true"` (profiling stays off by default). The optional `dir` query parameter (e.g. `/debug/jemalloc?dir=/prometheus`) points the temp file at a writable directory for containers with a read-only root filesystem.

### Enhancements
1. **Local storage observability.** The block-manager storage scheme now runs a local storage observer that reports the total size of unknown/unexpected objects in the local storage directory via the new `prompp_localstorage_unknown_bytes` gauge, making disk leftovers visible to operators.

### Performance
1. **Lazy block index buffer allocation.** Block writers previously allocated a 4 MiB index buffer per block-duration quant up front, including empty quants, which could reach several GiB of allocations on wide or sparse time intervals. The buffer is now allocated lazily on the first write, so empty blocks no longer hold multi-megabyte buffers.

### Fixes
1. **Heap-buffer-overflow in the outdated chunk merger.** `merge_outdated_samples_in_finalized_chunks` could keep iterating finalized chunks and dereference an already-exhausted samples span, causing a heap-buffer-overflow (observed on production heads, flagged by ASan). The merger now bails out as soon as the samples span is empty.
2. **Leftover temporary block directories cleaned up on startup.** The block `Manager` never loaded `*.tmp-for-creation` / `*.tmp-for-deletion` directories, so leftovers from a crash during compaction or persist leaked on disk forever. Startup now performs a best-effort cleanup of these directories before the initial reload.
3. **Go 1.26.5 security update.** Bumped the Go toolchain from 1.26.4 to 1.26.5, picking up standard-library fixes for an Encrypted Client Hello privacy leak in `crypto/tls` (GO-2026-5856) and a symlink-based root escape in `os` (GO-2026-4970). The remaining unfixed advisories are in unused code paths of indirect dependencies — the AWS S3 crypto SDK in `github.com/aws/aws-sdk-go` (GO-2022-0635, GO-2022-0646; only EC2 service discovery is used) and the deprecated `golang.org/x/crypto/openpgp` package (GO-2026-5932; not used) — and have no upstream fix available.

## v0.8.3

### Fixes
1. **Per-`DataStorage` metrics page memory leak.** Each `DataStorage` registered a metrics page in the global C++ metrics storage and only detached it on destruction, but detached pages are physically reclaimed only during C++ metrics collection — which was disabled by default in v0.8.2. With the collector off, every created-and-destroyed `DataStorage` leaked its metrics page (observed as steady heap growth on stage). `DataStorage` now owns its metrics object directly instead of registering it globally, so no page can leak. As a consequence the per-`DataStorage` `prompp_data_storage_*` metrics are no longer exposed to the C++ metrics collector.
2. **C++ metrics collector re-enabled by default.** The v0.8.2 use-after-free mitigation disabled the C++ metrics collector by default (`PROMPP_FEATURES=enable_cpp_metrics`) because it iterated metrics-page memory that could be freed concurrently by `remove_unused_pages`. Now that `DataStorage` no longer registers pages in the global metrics storage, nothing populates it in production, so that concurrent-free path is gone and the collector is safe to run unconditionally again. The `enable_cpp_metrics` feature flag is removed.

## v0.8.2

### Fixes
1. **C++ metrics collector disabled by default (use-after-free mitigation).** The Prom++ C++ metrics collector iterates C++ metrics-page memory on every scrape while those pages can be freed concurrently (`remove_unused_pages`), risking a use-after-free. The collector is now off by default and must be opted into via `PROMPP_FEATURES=enable_cpp_metrics`.

## v0.8.1

### Features
1. **Block-manager historical storage (feature-flagged).** Introduced a standalone `block.Manager`/`block.Compactor` that owns reading persisted blocks, applying retention, and compaction, replacing the embedded TSDB on the read path in server mode. The pre-existing historical TSDB path stays the default; enable the new engine via `PROMPP_FEATURES=enable_block_manager`. Adds compaction plan/result logging, restored block-manager gauges, and block-duration diagnostics metrics (`prometheus_tsdb_blocks_loaded_by_duration`).
2. **Disable core dumps feature flag.** Added `PROMPP_FEATURES=disable_coredumps`, which sets `RLIMIT_CORE` to 0 at startup so the kernel does not write core dumps into the working directory on crash. Lowering the limit needs no extra privileges, so it works in unprivileged Kubernetes pods.

### Enhancements
1. **DataStorage metrics.** Exposed a new family of `prompp_data_storage_*` metrics — per-encoder-type counts, finalized chunk counts, and timestamp state counts — giving operators visibility into the C++ data storage internals.

### Performance
1. **Faster `NewLabelsWithLSS`.** Added a dedicated `serialize_from_snapshot_to_buffer` binding so building Go label sets from an LSS snapshot serializes directly into a buffer, cutting allocations and copies on the hot path.
2. **Index writer optimization.** Reworked snapshot symbol collection to emit each label name once instead of once per value (a single hot name previously reached ~4.7k copies on a real LSS), cutting `write_symbols` time after shrink by a further ~16% on top of the btree change.

### Fixes
1. **Dependency security updates.** Bumped the Go `go.mongodb.org/mongo-driver` to v1.17.7 and the web UI `ws` (v8.21.0) and `form-data` (v3.0.5) packages, picking up upstream security fixes.

### Other
1. **GCC 16 C++ toolchain.** Upgraded the CI/devcontainer C++ toolchain to GCC 16.

## v0.8.0

### Features
1. **Instant-query optimization (feature-flagged).** Added an optimized instant-query path that returns a single point per series and can fetch all required data in one pass. It is especially effective for "latest point" queries, because the newest sample is already kept in the series encoder in an unencoded form, so reading it is effectively near-zero cost. This approach was previously used in the federate API and is expected to be most beneficial for rule evaluations without window functions. Enable via `PROMPP_FEATURES=enable_instant_query_feature`.
2. **Shrink QEB on head rotation (feature-flagged).** During head rotation, Prom++ keeps two heads in memory at once (the old head for conversion/querying and the new active head), which can cause RAM spikes every `min_block_duration` (2h). The Shrink Query Encoding Bimap (QEB) mechanism shares memory between old and new heads to reduce these spikes. Enable via `PROMPP_FEATURES=shrink_shard_copier` (or combine flags: `PROMPP_FEATURES=enable_instant_query_feature,shrink_shard_copier`).

### Enhancements
1. **Snapshot LSS type separation.** Decoupled the read-only label set snapshot into a dedicated `SnapshotLSS` type with its own variant, reducing the active head's variant footprint and improving type safety.
2. **GOST-compliant build hardening.** Enabled `FORTIFY_SOURCE=2`, stack protector, position-independent code, and additional compiler warnings (null-dereference, division-by-zero, array-bounds) across all C++ code including third-party libraries.
3. **GCC 14 and clang-tidy 21.** Upgraded the C++ toolchain to GCC 14.2.0 and clang-tidy 21.1.8 with new `bugprone-*` diagnostics enabled; all findings resolved.
4. **Go `/sync/*` runtime metrics.** The Prometheus Go collector now exports mutex and semaphore contention statistics from `runtime/metrics` (`/sync/*`) alongside the existing GC and scheduler metrics, making locker contention observable in production.
5. **Jemalloc resident memory metric.** Exposed jemalloc's resident set size as a new metric alongside the existing allocated/mapped stats, giving operators clearer visibility into the C++ allocator's memory footprint.
6. **Chunk recoder optimization.** Switched the chunk recoder to a seek-based decode iterator and tuned the Prometheus `chunkenc` encoder with `[[likely]]` annotations, giving roughly a 10% speedup on the recoder benchmark.
7. **Remote write data source refactor.** Reworked the WAL/encoder pipeline — extracted `SegmentSamplesStorage`, added a V2 WAL reader and `DataSourceV2`, and the shard now transparently switches between WAL format versions.
8. **Merge-shard series sets.** New generic `mergeShardSeriesSet` / `mergeShardChunkSeriesSet` iterators stream across shards without an intermediate merge buffer, lowering query memory pressure on sharded heads.
9. **Jemalloc arena pool recycling.** Arenas returned to the free pool are now reset and purged instead of being destroyed, with updated jemalloc build options. New metrics report arena pool releases and reclaimed bytes (`prompp_common_jemalloc_arena_pool_*`). Carried over from v0.7.11.

### Fixes
1. **Remote-read snappy DoS (CVE-2026-42154).** Backported the upstream fix (GHSA-8rm2-7qqf-34qm) — `/api/v1/read` now rejects snappy-compressed payloads whose declared decoded length exceeds the 32 MiB decode limit before allocation, preventing memory exhaustion via crafted small requests.
2. **Range-vector double-counting at step boundaries.** Backported the upstream Prometheus 3.0 fix (PR #13904) — both matrix selectors `metric[range]` and instant-vector lookback now use left-open, right-closed intervals `(t-range, t]` / `(t-lookback, t]`. Previously the closed `[t-range, t]` semantics caused range-vector functions like `sum_over_time`, `count_over_time` and `rate` to systematically include one extra sample at the left boundary, double-counting at step boundaries (upstream issue #14007) and producing inflated results when range and step were equal multiples of the scrape interval. Note: this is a behavior change for queries whose result depends on whether a sample exactly at `t-range` is included; existing dashboards and recording rules may see small numeric shifts.
3. **Azure AD remote-write client_secret redaction (CVE-2026-42151).** Backported the upstream fix (GHSA-wg65-39gg-5wfj) — `OAuthConfig.ClientSecret` in `storage/remote/azuread` is now typed as `config.Secret` instead of a plain `string`, so the value is redacted (`<secret>`) when serving the configuration via the `/-/config` HTTP API.
4. **Stored XSS in React web UI (CVE-2026-40179, CVE-2026-44903, CVE-2026-44990).** Backported upstream fixes (GHSA-vffh-x6r8-xx99, GHSA-fw8g-cg8f-9j28) — graph tooltips, the Metrics Explorer fuzzy results, the heatmap bucket tooltip, and the heatmap y-axis tick labels now `escapeHTML` metric names and label values (including `le`) before injecting them into `innerHTML`. As a defense-in-depth measure for the unpatched `sanitize-html` `<xmp>` bypass (GHSA-rpr9-rxv7-x643), the Flags page now also HTML-escapes the fuzzy-search output before passing it to `sanitize-html`, so the sanitizer never sees raw markup. Together this blocks script execution from crafted metrics ingested via scrape, remote-write, or OTLP and from operator-supplied command-line flag values.
5. **OpenTelemetry security update.** Upgraded `go.opentelemetry.io/otel/sdk` and the `otlptracehttp` exporter to v1.43.0, and additionally bumped `go.opentelemetry.io/otel` to v1.41.0 — mitigates a PATH hijacking CVE (GHSA-hfvc-g4fc-pqhx) in the BSD host-id detector and adds a 4 MiB response body limit to OTLP HTTP exporters, protecting against memory exhaustion from a misbehaving collector.
6. **Close WAL on shard rotation.** Shard rotation now explicitly closes the outgoing WAL via a dedicated `ClosedWal` sentinel instead of leaking the handle, preventing stale WAL readers from racing with newly-rotated shards.
7. **Go 1.26.4.** Bumped Go to 1.26.4, pulling in the latest stdlib security fixes from the 1.26.x series.
8. **aarch64 jemalloc page size.** Aligned the jemalloc build with the aarch64 host page size so ARM64 builds no longer hit a configuration mismatch under the GCC 14 toolchain.
9. **Gorilla float encoder length overflow.** Fixed the XOR value encoder in `chunkenc` — a 64-bit-wide XOR difference produced a length of 64 that overflowed the 6-bit length field; the value is now masked so it wraps to the `0`-means-64 encoding, preventing corrupted samples in chunks containing such values.
10. **Dependency security updates.** Bumped `google.golang.org/grpc` to v1.79.3, `golang.org/x/net` to v0.55.0, and `golang.org/x/crypto` to v0.52.0 on the Go side, plus the web UI `ws` package to v8.20.1, picking up upstream security fixes.

### Other
1. **Bazel Bzlmod migration.** Migrated `pp/` to Bzlmod and refreshed `rules_cc`, `rules_foreign_cc`, and `bazel_clang_tidy` to resolve dependency conflicts that had blocked further updates of the C++ build stack.

## v0.7.11

### Enhancements
1. **Jemalloc arena pool recycling.** Arenas returned to the free pool are reset and purged instead of being destroyed, with updated jemalloc build options. New metrics report arena pool releases and reclaimed bytes (`prompp_common_jemalloc_arena_pool_*`).

### Other
1. **GCC 14 C++ toolchain.** The CI/devcontainer image and Bazel configuration on this branch build the C++ core with GCC 14.

## v0.7.10

### Fixes
1. **`highestSentTimestamp` reported in milliseconds.** The `prometheus_remote_storage_queue_highest_sent_timestamp_seconds` metric was emitted in milliseconds, causing the shard controller to compute a huge lag and falsely trigger the `PrometheusRemoteWriteDesiredShards` alert.
2. **Catalog sync with deleted records.** When reading the catalog and compacting the log, records with `deletedAt != 0` are now dropped eagerly instead of lingering in memory until the next cleanup pass.
3. **`lastPri` in the priority-weighted locker.** Fixed the `lastPri` pointer update in `util/locker/priweighted` when the tail waiter is cancelled — the priority-prefix invariant could previously be violated, leading to potential hangs.
4. **Go 1.25.9.** Bumped Go from 1.25.8 to 1.25.9, pulling in stdlib security fixes for `crypto/x509` (chain building and policy validation DoS), `crypto/tls` (TLS 1.3 KeyUpdate DoS), `html/template` (XSS via JS template literal context tracking), `archive/tar` (unbounded allocation on GNU sparse), and `os` (TOCTOU in `Root.Chmod` on Linux).
5. **npm dependency security updates.** Updated `follow-redirects` (auth header leak on cross-domain redirect) and `lodash` (prototype pollution and code injection in `_.template`) in the web UI.

## v0.7.9

### Features
1. **WAL v2 and remote write encoding.** Introduces a new WAL read/write path (v2) with refactored segment sample storage and remote-write protobuf encoding, version-aware segment handling when switching between WAL file formats, and related metrics and Go bindings updates.

### Fixes
1. **`op_top` in query strings.** Fixed PromQL string serialization for the `op_top` aggregator so expressions round-trip correctly in rules and anywhere queries are printed.
2. **Outdated corrupted head on GC.** Catalog garbage collection now removes stale corrupted head directories instead of leaving them on disk indefinitely.

### Enhancements
1. **Environment-driven defaults in configuration.** Settings that were only applied via environment variables are now folded into default configuration, aligning operator defaults with the main configuration model.

## v0.7.8

### Fixes
1. **Jemalloc VmPTE growth.** Tuned jemalloc configuration to prevent unbounded virtual address space growth when using custom arenas (create/destroy pattern). Added `retain:false`, `abort_conf:true`, and set `muzzy_decay_ms:0`, eliminating multi-GB page table overhead.
2. **gRPC authorization bypass CVE.** Updated `google.golang.org/grpc` from v1.78.0 to v1.79.3 to fix an authorization bypass via missing leading slash in `:path` (GO-2026-4762).
3. **npm dependency security update.** Updated `picomatch` to fix a high-severity ReDoS and method injection vulnerability.

## v0.7.7

### Features
1. **Custom PromQL functions.** Added `op_defined`, `op_replace_nan`, `op_smoothie`, `op_zero_if_none` window functions and `op_top` aggregation operator for operational monitoring — checking metric freshness, replacing NaN values, smoothing time series, and top-K aggregation.

### Performance
1. **Three-stage remote write parallelization.** Remote write pipeline now uses a three-stage parallel architecture, improving throughput for high-volume metric delivery.
2. **Reworked remote write encoding.** Remote write protobuf encoding redesigned with message boundary tracking and improved segment iteration, reducing encoding overhead.
3. **Jemalloc arena allocators.** DataStorage now uses jemalloc arena-based allocators with size class awareness, improving memory allocation patterns and reducing fragmentation.
4. **Composite type independence.** Refactored internal composite types (Symbol, LabelNameSet, LabelSet) to be independent of underlying filament storage, improving data access patterns.
5. **Removed unnecessary indirections.** Eliminated `std::unique_ptr` overhead from LabelSet storage and simplified the scrape adapter interface by removing the redundant `AppendScraperHashdex` method.

### Fixes
1. **OpenTelemetry PATH hijacking CVE.** Upgraded OpenTelemetry SDK to v1.40.0 to address a high-severity arbitrary code execution vulnerability via PATH hijacking.
2. **Go 1.25.8.** Updated Go from 1.25.7 to 1.25.8; the release includes security fixes for `html/template`, `os`, and `net/url`.
3. **npm dependency security updates.** Updated vulnerable npm packages in the web UI, including `immutable` (prototype pollution).

## v0.7.6

### Fixes
1. **Sample count in WAL batch segments.** Fixed incorrect sample counting when adding segments to a batch: the segment now properly returns `sampleCount` from `SamplesStorage` and resets the counter, preventing miscounted ingestion metrics.

### Features
1. **DefaultSampleAgeLimit feature flag.** Added a feature flag to control the default sample age limit, allowing operators to enable or disable the age-based sample filtering without changing global configuration.

### Enhancements
1. **Label limits applied at adapter level.** The adapter now reads label limits from the global configuration via a new `ApplyConfig` method and stores them atomically, ensuring label limits are enforced consistently without restarts. Configuration errors now cause an immediate exit to prevent silent misconfigurations.

## v0.7.5

### Fixes
1. **Platform-specific jemalloc page size for ARM64.** On ARM64 systems (e.g. Raspberry Pi 5) the kernel page size can be 16KB or 64KB, while jemalloc was hardcoded to 4KB. This caused an immediate crash with "Unsupported system page size". The build now sets the appropriate lg-page for ARM64 (64KB) and keeps 4KB for x86_64.
2. **Vector erase bug.** Fixed a bug in `BareBones::Vector::erase` that could cause incorrect behavior in optimized builds; the implementation now uses `destroy_n` / `uninitialized_default_construct_n` instead of manual loops.

### Enhancements
1. **WALGoHeadHashdex.** `WALGoHeadHashdex` has been introduced to optimize the addition of data from rules stored in the transaction head, avoiding unnecessary copying and allocation.
2. **C++ malloc metrics.** Added metrics for memory allocations from C++ code (atomic counters and optimized calculation), enabling better observability of allocator behavior.
3. **Remote write parallel encoding.** Refactored remote write message encoding: encoding from a batch to a protobuf message is now parallelized, which speeds up the encoder.
4. **Go 1.25.7.** Updated Go from 1.25.5 to 1.25.7; the release includes security fixes for crypto/tls, crypto/x509, and the go command, plus compiler fixes.

### Performance
1. **More pools.** Head and related code now use a pool provider for reusable objects, which has reduced the number of allocations.

### Other
1. **CI: workflow_dispatch and golang lint image.** Added manual trigger (`workflow_dispatch`) to the CI image build workflow and corrected the golang lint image tag (gcc-tools-x86_64 → gcc-tools-amd64) to match the built image.

## v0.7.4

### Fixes
1. **Leak tmp-for-creation dirs on conversion errors.** If an error occurs during head to historical block conversion it may lead to leaking resources on disk in form of dirs with suffix tmp-for-creation. It was fix with defer housekeeping.

### Enhancements
1. **Rebuilt record rules tracking staleness.** Rule evaluation now handles staleness more robustly and optimal with C++ bitsets instead of Go maps.
2. **Rules engine rework (recording + alerting).** Introduced a dedicated rules implementation in `pp-pkg/rules` (manager/group/origin, concurrency executor), added fixtures, and significantly expanded test coverage.
3. **Feature flags refactoring.** Simplified and consolidated feature flag wiring across components. Most
commonly used features setted by default, so no PROMPP_FEATURES environment needed in general setups.
3. **Publish container image to GHCR.** CI now publishes container images to GitHub Container Registry in addition to existing publishing flow.

### Performance
1. **Append optimizations.** Reduced allocations and overhead in the ingestion/append path (pooling sharded objects and tasks, avoiding per-task maps/closures, deferring staleness mapping allocation until rotation) and added an appender benchmark to track improvements.

### Other
1. **Decoding table migration.** Migrated/refactored decoding table and related encoding/decoding primitives, with broad updates to tests (primitives/series index/WAL) and minor internal consistency cleanups.

## v0.7.3

### Enhancements
1. **Improved Metrics Collection from C++ Components.** The mechanism for retrieving metrics from C++ code has been refined. This enhancement enables quick addition of metrics to the TSDB core, providing up-to-date information for further optimizations.
2. **High-Cardinality Metric Splitting in Federation API.** Added the ability to split high-cardinality metrics when returning them via the federation API. The protocol accumulates all metrics with the same name in memory before writing them to the output buffer, which could cause significant memory spikes. The feature flag `federation_split_families` now allows limiting the number of accumulated metrics. This slightly increases the page size but reduces memory spikes. Recommended value is 10,000.
3. **Optimized Allocations During Head Conversion and Historical Block Operations.** Allocations have been optimized during head-to-historical block conversion and when working with historical blocks. These are minor optimizations in performance-critical code paths.
4. **Refactored RemoteWrite Metrics Delivery.** The mechanism for sending metrics via the RemoteWrite protocol has been redesigned. The main change is the parallelization of data preparation and transmission, allowing metrics to be sent 100% of the time, which is critical for high data throughput. Additionally, message size calculation for large data streams has been corrected. Previously, messages could grow up to 30K samples despite the `max_samples_per_send` configuration parameter. This behavior has been fixed.

## v0.7.2

### Fixes
1. **Bound remote_write `max_sample_age` to retention.** The remote write configuration parameter `max_sample_age` is now constrained by `storage.tsdb.retention.time`. Previously, when not explicitly set, it defaulted to 30 days. That could lead to WAL files accumulating on disk if the remote target was unavailable.
2. **Remove temporary files for unloaded series.** Temporary files created when unloading series from memory are now removed. These files are never read again after being closed but can be large; removing them reduces disk usage.

### Enhancements
1. **Minor optimizations.** Various small performance and maintenance improvements.

## v0.7.1

### Fixes
1. **Fixed shard calculation in RemoteWrite.** Previously the number of shards could exceed the required amount.
2. **Encoder version check when restoring the last head.** If the WAL file encoder version differs from the current one, that WAL is considered impossible to continue and the head is rotated to create an up-to-date WAL.
3. **Fixed data race causing service crashes.** A mutex was added to linearize tasks when loading evicted series into memory across multiple shards, preventing race conditions.
4. **Skipped empty labels in OTLP Protobuf message processing.** Empty labels are now ignored during processing.
5. **Fixed shard count change application.** On-the-fly shard count changes now trigger forced rotation immediately, instead of waiting for the next scheduled rotation.
6. **Renamed TSDB state metrics.** Metrics have been renamed to align with standard vanilla Prometheus metrics.

### Enhancements
1. **Optimized allocations of cross-shard objects.** Objects are now allocated and freed together in contiguous memory.
2. **Optimized concurrent execution of recording rules.** Rules that do not depend on other rules in the group append data into a single shared batch which is added to the head once. This significantly speeds up recording rules.
3. **Reduced allocations in instant queries.** The number of allocations in instant queries, commonly used in the federate API, has been significantly reduced.
4. **Optimized sample decoding.** Removed intermediate in-memory sample storage and double-copying during decoding.
5. **Removed unused code.** This reduces the final binary size.
6. **Minor optimizations.** Various small improvements have been made to enhance overall performance.

## v0.7.0

### Fixes
1. **Improved StaleNaN Tracking.** The logic for tracking and recording StaleNaN values has been redesigned. The state can now migrate during rotation, allowing StaleNaNs to be tracked throughout the service's lifetime.
2. **Binary File Permissions in Containers.** Fixed permissions on binary files in the container. Permissions are now set to 755, allowing the container to run with a different user UID.

### Features
1. **Background Series Copy During Rotation.** Copying series data from the old head to the new one during rotation is now performed in the background, eliminating long blocking of the active head.
2. **Gradual Head Conversion to Historical Blocks.** Introduced a mechanism for gradual conversion of heads to historical blocks. Previously, all unconverted blocks were loaded into memory and converted at startup, which could lead to high resource consumption. Now, a limit is set on the number of loaded heads. New heads will evict older ones, which will only be loaded when newer heads are successfully converted and unloaded from memory.
3. **New Sample Serialization Model.** A new model for sample serialization in queries has been implemented. This allows markup code to execute outside the active head lock, moving execution to the data reading phase. In the future, we plan to eliminate data copying during queries by using shared memory instead.
4. **C++ to Go Metrics Transfer.** Added a mechanism for transferring metrics from C++ code to Go, enabling precise metric collection without locking the active head.

### Enhancements
1. **Task Execution Refactoring.** A major refactoring has been conducted to rebuild the concurrency model for task execution in hot data. The new model provides more control over operations and more extension points.
2. **Optimized Relabeling Allocations.** Relabeling allocations have been optimized to improve performance and reduce memory usage.
3. **Seek Method Optimization.** The `Seek` method of the sample iterator has been moved to C++, significantly improving its performance. This is especially noticeable in the execution time of rules.

### Other
1. **Tracy Wrapper for Benchmarking.** Introduced a wrapper around Tracy to enhance benchmarking and provide more detailed insights into code bottlenecks.

## v0.6.4

### Features
1. **Disable Block Compaction Flag.** Added a feature flag `disable_block_compaction` to disable the block compactor. This flag optimizes operation when integrating with Thanos.

## v0.6.3

### Fixes
1. **Historical Block Save Race Condition.** Fixed a race condition when saving a historical block that could cause the compactor to start reading the block before `fsync` was called on its files after writing.
2. **Compactor Scheduling Error.** Fixed an incorrect compactor scheduling bug that could lead to a slice bounds out-of-range error and service crash.
3. **Corrupted Block Marker Logic.** Improved handling of the corrupted hint. The marker can now be removed if the block is successfully read during the update of the available blocks list.

## v0.6.2

### Fixes
1. **Head Status Update During Rotation.** Fixed an issue where the head status could remain `active` if `storage.tsdb.retention` was set to zero, such as when running in agent mode. This caused the RemoteWrite loop does not transit to the next head.

## v0.6.1

### Fixes
1. **Empty Block Creation Check.** Added validation to prevent the creation of empty historical blocks during conversion under specific conditions.
2. **Handling of Corrupted Historical Blocks.** Improved handling of corrupted or empty historical blocks to prevent service crashes.
3. **Startup Error Handling.** Fixed an issue where errors occurring before the TSDB initialization could lead to a deadlock, requiring a manual process termination.

## v0.6.0

### Fixes
1. **Remove chunks data on convertion.** Prompptool now remove chunks_data on convertion vanilla wal. This files may obtain a lot of mmapped memory in runtime.

### Features
1. **Unused Data Unloading.** In most cases, queries touch only 6–8% of all series in TSDB. Other series can be unloaded to disk and loaded on demand. This feature can save up to 20% of RAM utilization and does not have a visible impact on querying unloaded series. If a series is queried by rules, it will not be unloaded. This feature is disabled by default and can be activated with the feature flag `unload_data_storage`.
2. **Omitting Out-of-Order StaleNaN Samples.** Unlike vanilla Prometheus, Prom++ allows adding out-of-order samples and overwriting existing data when timestamps match. However, this behavior conflicts with the handling of StaleNaNs, which are sometimes intentionally written over existing data or with a delay to be automatically discarded if fresher data is available. Now, the mechanism for writing to past timestamps no longer applies to StaleNaNs.

### Enhancements
1. **Scrape Parser Optimization.** A double pass process was used for scraped data: parsing and then reading parsed data with sharding samples. This allowed parsing the text once and quickly reading samples in all shards in parallel. However, it used a substantial amount of memory due to the intermediate state of parsed samples based on the source bytes buffer. In this version, new compression algorithms have been added, reducing the memory requirement by up to 10%.
2. **File Caches Reduction.** WAL files are read once and then written to only. To reduce cache pages in memory, the files are reopened with the flag `O_WRONLY` after reading. Also added a syscall `fadvise` to mark written and read pages as no longer needed. This reduces excessive caching.
3. **Dependency Updates.** Dependencies have been updated to mitigate CVEs.

## v0.5.2

### Fixes
1. **Flushing corrupted shard.** On start all heads try to convert which include flushing buffered data to disk. It may led to crashin on start if there is a corrupted not persisted head.

## v0.5.1

### Fixes
1. **Incorrect Regex Part Caching.** The matcher processing pipeline previously had legacy caching of regex parts based on pointer addresses, which led to incorrect behavior with certain regex patterns like `variant1|variant2|variant3`. This caching had no impact on performance, and thus it was removed.

## v0.5.0

1. Base Prometheus version bumped to 2.55.1. It's unlock switch from Prometheus 3.x installations to Prom++.
2. Update dependencies to mitigate CVEs.
3. Fixing potential problems found with static analysis.

## v0.4.0

### Fixes
1. **Use non-exclusive lock for head conversion.** Conversion is long operation with disk writes. It is read-only for rotated head, so queries may be done in parallel.

### Features
1. **Added feature flag `head_default_number_of_shards` to adjust the number of shards (default is 2).** Increasing the number of shards improves write operations while potentially slightly slowing down read operations and increasing memory consumption. This feature flag is temporary and will be removed in favor of automatic shard count calculation in the future.
2. **Introduced a two-stage process for series selection queries by matchers.** The first stage parses the regular expression using prefix trees from the index, which executes quickly but requires locks on the index during its execution. The second stage handles posting operations, which are resource-intensive due to data decoding and set operations on series IDs. By separating these stages, write locking time is reduced and read parallelism is increased since posting operations can use lightweight snapshot states without blocking appends.
3. **Implemented optimistic non-exclusive relabeling locks for data updates.** Since new series appear infrequently, if all data in a append operation is already cached in relabeling, that stage does not lock the series container or indexes. Exclusive locking only occurs when new data must be added. This mechanism works only when intra-shard parallelization is enabled (disabled by default).
4. **Added a mechanism for executing tasks on a specific shard instead of all shards.** This capability is essential for upcoming performance improvements.

### Enhancements
1. **Added metrics tracking the waiting time for locks and head rotations.** These metrics improve observability of internal delays and contention, enabling better diagnostics and tuning opportunities.
2. **Moved lock management inside task execution rather than across the entire task duration depending on task type.** This change can yield slight performance improvements when intra-shard parallelization is enabled by reducing unnecessary lock holding time.
3. **Small performance fixes.** In several parts of code there are bytes to string conversions. In some places it was not safe. In all places it was not optimal.
4. **Eliminate head allocations in original TSDB.** Prometheus TSDB used only as historical block querier and compactor. It is not necessary to allocate any buffers in it's head.

## v0.3.4

### Fixes
1. **Processing Several Backslashes in the End of Label Value.** Metric parser had incorrect processing of even number of backslashes at the end of label name or value.
2. **Handling Head in Querier on Rotation.** In some cases on rotation querier may have lost data on rotation.
3. **Priority Semaphore on Head.** In some specific setups exclusive tasks like reconfigure, rotate or shutdown could get stuck in lock awaiting after all normal-priority requests. We use semaphore with 2-level priority interface to push priority tasks in front of waiters queue.

## v0.3.3

### Fixes
1. **Fixed Snapshot Handling in ChunkQuerier.** Last updates led to loosing snapshots in ChunkQuerier that caused incorrect behaviour of RemoteRead API.

## v0.3.2

### Fixes
1. **Fixed Task Duplication in WAL Commits:** which was causing excessive disk access. Now, a commit task is queued only upon the first achievement of the sample limit in a WAL segment.

### Enhancements
1. **Increased the Sample Limit in WAL Segments:** The previous soft limit of 10K, hardcoded as a constant, is now converted to command-line flag with default raised to 100K.

### Features
1. **Added a Feature-flag to Disable Commits During RemoteWrite Requests.** This is an experimental flag and will be replaced with a generalized persistence level setting in the future.

## v0.3.1

### Fixes
1. **Fixed Channel Overflow and Shard Goroutine Deadlock:** A bug that caused channel overflow and deadlocks in shard goroutines has been fixed. The change ensures that tasks are added to the channel only from external goroutines, preventing these issues.
2. **Fixed Series Snapshot Memory Hanging:** We've corrected an issue where series snapshots were not getting cleared from memory due to problems with Finalizers in Go. The snapshots involved pointers to memory allocated in C++, and the garbage collector did not always trigger the Finalizer, causing memory to linger.
3. **Corrected Potential Object Retention Errors in fastCGo Calls:** There were potential errors related to object retention during fastCGo calls. While most of these were specific to test code, some could cause runtime errors in rare situations. These have now been addressed to improve stability.

### Enhancements
1. **Optimized Series Copying During Rotation:** We've made series copying during rotation much more efficient, reducing the time required by 7.5 times. To avoid pauses in the garbage collector, we're using the standard CGo mechanism for this process. Currently, this feature is under a feature flag and is being tested on select clusters to ensure stability and correctness. Once these tests are successful, we plan to enable it for all clusters.
2. **Revamped Task Execution System on Shards:** The task execution system on shards has been restructured to separate series processing from data handling. Each now operates with its own queues and locks, which is expected to boost the requests per second (RPS) for both read and write operations.
3. **New Feature Flag for Multiple Goroutines per Shard:** We've introduced a feature flag that allows running multiple goroutines per shard. This change is aimed at improving the scalability of read request handling, while still maintaining proper locking for exclusive write operations. This setup is particularly beneficial in scenarios where read requests heavily outweigh write requests. We are actively testing this feature on our clusters to determine the best concurrency levels before rolling out automatic tuning options.
4. **Optimized Internal Encoders and Decoders:** We use StreamVByte encoding in data storages. We optimize some operations inside this encoding to reduce instructions and memory jumps. This optimizations reduce CPU time by 10% on this operations.

## v0.3.0

### Enhancements
1. **Concurrent Data Ingestion**: Removed the exclusive lock during data ingestion, allowing for concurrent processing of batches. Insertion tasks are split into four sequential subtasks: relabeling, resharding new series, cache updating, and data insertion. This change speeds up insertions but may impact read performance. Future updates will focus on balancing read/write priorities.
2. **Improved Series Snapshot Management**: Redesigned snapshot handling to create new snapshots only on memory reallocation. This reduces RAM usage by ~10% and improves read request processing times. Further improvements expected with stabilized series copying during rotations.
3. **Optimized Series Insertion**: Minor optimizations for new series insertion. Noticeable 5% time savings when copying series during rotations.

## v0.2.6

### Fixes
1. **Fill Sources in meta.json**: The compactor writes the compaction.sources section in the meta.json file as a union of its parent sources. Thus, by creating blocks with empty sources, we end up making all blocks without sources. On the other hand, Thanos compactor relies on the list of sources to delete outdated blocks. Accordingly, blocks with an empty list of sources are automatically subject to deletion.

## v0.2.5

### Fixes
1. **Infinite Recursion During Head Conversion**: Fixed a bug in the logic where converting the head to a historical block could lead to infinite recursion.
2. **Memory Retention Issue in RemoteRead API**: Fixed a memory retention issue with recoded chunks during raw chunk requests via the RemoteRead API. A memory pointer was incorrectly held, allowing the garbage collector to reuse memory while it was still being accessed, potentially leading to segmentation faults.

## v0.2.4

### Fixes
1. **Feature Flag for Series Copy During Rotation**: The series copy operation during rotation has been placed behind a feature flag. This change addresses the high cost of the operation, which could temporarily render the service unavailable.

## v0.2.3

### Fixes
1. **Regular Expression Handling**: Fixed a bug in regular expression handling that occasionally led to out-of-bounds errors and crashes. The code handling regular expressions now has additional test coverage, including fuzz testing under ASAN, uncovering no further issues.

### Features
1. **Active LabelSets Copy during Rotation**: Active labelSets are now copied from the previous head during a rotation. This reduces index update load during the first scrape interval post-rotation. While the rotation itself no longer impacts resource consumption, there is a slight CPU usage spike due to the compactor running afterward.
2. **RemoteRead Support for Raw Chunk Data**: Added support for requesting raw chunk data via the RemoteRead protocol, enabling integration with external systems like Thanos. Since Prom++ encodes chunks in the active head differently from Prometheus, chunks are re-encoded upon request. Although this is not as efficient as Prometheus, it is more cost-effective than a full data unpack via RemoteRead.

### Enhancements
1. **WAL Encoding Tweaks**: The condition for selecting alternative timestamp encoding in the WAL encoder has been fixed. This generally results in a more compact WAL. Compatibility is maintained, and the previous incorrect condition caused no issues other than slightly increased disk usage.
2. **Multi-Architecture Docker Images**: Added support for building multi-architecture Docker images.
3. **WAL Encoder Cleanup**: Removed unused code from the WAL encoder, leading to a slight reduction in CPU usage.

## v0.2.2

### Fixes
1. **OTLP Handler**: Refactored the OTLP handler to resolve issues with duplicated data entries, reducing memory consumption and eliminating unnecessary conversions.

### Features
1. **Instant Query**: Introduced an Instant Query feature to optimize federation queries, which reduces CPU consumption and speeds up query processing.
2. **Refill Handler**: Added a new refill handler for improved system efficiency.
3. **Add arm64 builder**.

### Enhancements
1. **Chunk Recorder**: Optimized the Chunk Recorder to speed up block creation and reduce CPU usage during rotation.

## v0.2.1

### Fixes

1. **Bug fixed in parsing the flag for the maximum log file size**.

## v0.2.0

### Fixes

1. **User interface language switcher stuck**: Fixed an issue where the interface language switcher would not refresh display upon changing the language.
2. **Bug in head-to-historical block** conversion that caused blocks to be created with incorrect time boundaries, resulting in "overlapping blocks" log messages.

### Features

1. **Read-Only snapshots for LabelSets storage.** We've added read-only snapshots for label-sets storage, allowing retrieval without locking the current head. This enhancement should improve service throughput. Query will return a list of series IDs and a label-sets storage snapshot, while label-set extraction is handled by a request-processing goroutine on demand.

### Enhancements

1. **Unified encoder storage.** Encoders of different types are now stored within a single union container, instead of separate storages. This optimization reduces memory consumption and improves transitions between encoders. Some encoder types effectively act as pass-throughs, utilizing less than 10% of allocated memory. By unifying these encoders, we significantly reduced unused memory, achieving around a 10% memory improvement in sample storage.
2. **Improved monotonic sequence encoding.** Previously, transitioning from monotonic integer sequence encoding to a general encoder like GorillaValues required finalizing the current data chunk and starting a new one, increasing memory and operation costs. We've introduced a new encoder type that allows such transitions within a single chunk without data re-encoding and finalization. Now, a chunk is only finalized upon reaching 255 points.
3. **Simplified OutOfOrder point handling.** OutOfOrder points are now merged into readable data every 5 minutes by a Go ticker, simplifying the C++ storage code, which no longer tracks these points.
4. **Head rotation optimization.** Continuing our head rotation optimizations, we have separated the timing of converting the head into a historical block from its handover to the compactor.
5. **Sample configuration in release artifacts.** Added a example configuration to the release artifacts, allowing users to launch examples without having to copy this file from the documentation.
6. **Version 3 of the block catalog and corresponding migrations.** Version 2 is still in use. This change enables the ability to roll back to this version from future releases.
7. **Profiling metrics for the service.**

## v0.1.8

### Fixes

1. **CPU load issue during head rotation.** We addressed an issue where CPU load spiked due to aggressive index rebuilding on head rotation. The index updates have been redesigned to be lazy, meaning they now update upon request. This change has effectively reduced the CPU load.
2. **Decoupling head rotation and conversion timing.** To further reduce system load, we have staggered the timing between head rotation and the conversion of the previous head into a historical block. This staggered approach helps to maintain smoother operations.
3. **Potential concurrency bug with SharedMemory.** A bug involving potential concurrent access to SharedMemory has been fixed to ensure stable and safe operations across different processes.

## v0.1.7

### Fixes

* **Catalog corruption fixes.** Improved catalog recovery rules in cases of corruption, preventing service start-up failures.
* **Improved catalog file writing.** Now tracking the offset of the last successful write, ensuring invariant writing, and preventing potential issues during write errors.
* **Safe catalog compaction.** The catalog compaction process is now performed using a new file instead of overwriting the existing one. This change prevents data corruption if the compaction process is interrupted. The result is renamed to the original upon successful completion.
* **Handling missing blocks.** If a catalog entry references a head missing on disk, such records are now skipped, avoiding endless waiting and blocking of data sending via the RemoteWrite protocol. Exceptions are made for new and active heads, where the absence is considered temporary and requires awaiting resolution.
* **Error handling improvements.** Enhanced error wrapping and handling to reduce message length and add useful details, simplifying diagnostics and troubleshooting.
* **Handling option `trackTimestampsStaleness`.** This options has turned off setting scrape time for series w/o parsed timestamps, it leads to incorrect timstamps and errors in attempt to write WAL.
* **Disk-based retention.** Disk-based retention check now include our WAL in calculation.

### Features and enhancements

* **Sample storage optimization.** In the sample storage, if the last point is `StaleNaN`, it is now recorded using a single bit in the chunk encoder type instead of as a number. This change allows the use of cheaper encoders and avoids writing new data for completed series.
* **PromPPTool: Remove heads after convertation.** Now converted heads removed from disk by default.

## v0.1.6

### Fixes

* Parsing error when there is no trailing empty line.
* Incorrect handling of anchors in regular expressions within queries.
* Error in splitting blocks when converting wall of vanilla Prometheus.
* Error on sending data by RemoteWrite protocol when merging multiple series into one during output relabeling.
* Error leading to the creation of a new head during restart before rotation.
* Rotation error when unable to write wal to disk.
* Data omission on reading immediately after rotation.

### Features and enhancements

* Remove converted vanilla wals.
* Remove outdated corrupted heads.

## v0.1.5

### Fixes

* Taking into account the cardinality of negative matchers.
* Fixed heap buffer overflow bugs.

## v0.1.3

### Fixes

* Fix processing matchers with empty variant (i.e. label=~"(|something)")
* Fix sending empty messages with remote write protocol

### Features and enhancements

* Decompress snappy in cpp on processing remote write request
* Bump GCC version to 13
* Optimise inner structures by memory
* Update and tidy dependencies

## v0.1.2

### Fixes

* Fix startup after crash
* Fix prompptools convert our WAL to blocks time bounds

### Features and enhancements

* Optimized memory on RemoteWrite
* Reduce iops with commit window

## v0.1.1

### Features and enhancements

* Minor memory usage optimization
* Added metric queried_series (number of requested series by caller)

## v0.1.0

### Features and enhancements

* Enable Remote Write
* Accelerate startup
* Minor CPU and memory optimisations
