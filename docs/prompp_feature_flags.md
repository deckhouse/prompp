---
title: Prom++ feature options
sort_rank: 13
---

# Prom++ feature options

Prom++ reads a list of options from the `PROMPP_FEATURES` environment variable at start.
These options are separate from the `--enable-feature` flag of Prometheus, which the
[feature flags](feature_flags.md) page describes.

The options are not a stable interface. A release can add an option, remove an option or change a default.
This page describes two release lines:

- **0.8 line**: the releases `v0.8.0` to `v0.8.21` and the `release-0.8` branch.
- **Next line**: the `pp` branch, which is not released yet (planned as 0.9).

If a field has no note about a line, it applies to both lines.

## Syntax and parser behaviour

```
PROMPP_FEATURES="default_sample_age_limit=2h,federation_split_families=10000,disable_coredumps"
```

- The value is a comma-separated list of `name` or `name=value` items. Spaces around a name and around a value are ignored. Empty items (for example, after a comma at the end) are ignored; the releases `v0.8.11` to `v0.8.14` report an empty item as an unknown option with `option=""`.
- Prom++ reads the variable one time at start. Restart the process to apply a change.
- If a name is in the list more than one time, the last item is used. The order of the items has no effect: Prom++ applies the options in the alphabetical order of their names. Before `v0.8.15`, Prom++ applies each item in the order of the list.
- **An option that takes no value ignores a value.** `disable_coredumps=false` disables core dumps. To turn such an option off, remove it from the list.
- **Unknown name:** Prom++ ignores the name and continues to start. Since `v0.8.11` it writes this line at the `warn` level: `msg="Unknown PROMPP_FEATURES option." option=<name>`. Earlier releases ignore the name and write nothing.
- **Incorrect value:** Prom++ writes one line at the `error` level, ignores the option and continues to start.
- An option that is applied writes one line at the `info` level.

After each upgrade, search the log for `Unknown PROMPP_FEATURES option`. An option that the new version does not know has no effect, and the log line is the only sign.

Since `v0.8.9`, `prompptool` reads the same variable.

### `PROMPP_FEATURES_DEFAULT`

Since `v0.8.15` the optional `PROMPP_FEATURES_DEFAULT` environment variable holds the set of options that you expect (#523).
Prom++ does not apply this variable. It only compares the variable with `PROMPP_FEATURES` at start:

- The `prompp_features_differ_from_default` gauge is `1` if the sets are different and `0` if they are equal. The gauge exists only when the variable is set.
- If the sets are different, Prom++ writes a `warn` line with the `added`, `removed` and `changed` fields.
- The comparison ignores order and spaces. Values with the same meaning are equal: `default_sample_age_limit=60m` and `=1h`, `head_read_concurrency` and `head_read_concurrency=1`. For an option that takes no value, a value is compared as text: `disable_coredumps` and `disable_coredumps=false` are reported as different.

## Options whose default changed between the lines

The next line inverted three defaults and removed one option (#439). An option name from one line is unknown in the other line.

| Feature | 0.8 line | Next line |
|---|---|---|
| Instant query path | Off. Turn on with [`enable_instant_query_feature`](#enable_instant_query_feature). | On. Turn off with [`disable_instant_query_feature`](#disable_instant_query_feature). |
| Shrink of the series index at head rotation | Off. Turn on with [`shrink_shard_copier`](#shrink_shard_copier). | On. Turn off with [`disable_shrink_shard_copier`](#disable_shrink_shard_copier). |
| Block manager for persisted blocks | Off. Turn on with [`enable_block_manager`](#enable_block_manager). | On. Turn off with [`disable_block_manager`](#disable_block_manager). |
| Unload of head data from memory | On. Turn off with [`disable_unload_data_storage`](#disable_unload_data_storage). | Always on. No option. |

## Head and storage

| Option | Value | Lines |
|---|---|---|
| [`head_read_concurrency`](#head_read_concurrency) | integer, optional | both |
| [`head_default_number_of_shards`](#head_default_number_of_shards) | integer | both |
| [`disable_commits_on_remote_write`](#disable_commits_on_remote_write) | none | both |
| [`enable_wal_writer_v2`](#enable_wal_writer_v2) | none | both |
| [`disable_shrink_shard_copier`](#disable_shrink_shard_copier) | none | next |
| [`shrink_shard_copier`](#shrink_shard_copier) | none | 0.8 |
| [`disable_unload_data_storage`](#disable_unload_data_storage) | none | 0.8 |
| [`disable_auto_sharding_observe`](#disable_auto_sharding_observe) | boolean, optional | next |
| [`enable_auto_sharding`](#enable_auto_sharding) | boolean, optional; `true` is unsupported | next |
| [Auto-sharding observer settings](#auto-sharding-observer-settings) | varies | next |

### `head_read_concurrency`

- **Value:** an integer, the number of extra worker goroutines for each head shard. An empty value means `1`.
- **Default:** `1`. Each shard has 2 base workers and 1 extra worker.
- **Effect:** sets the number of extra workers. The size of the task queue of a shard and the limit of concurrent head operations grow with the number of workers.
- **Versions:** since `v0.5.0` (#112). Since `v0.7.4` the default is `1`, thus `head_read_concurrency` and `head_read_concurrency=1` change nothing.
- **Use and risk:** a larger value lets more queries and appends run on one shard at the same time and uses more CPU. `0` removes the extra worker. Do not set a negative value: the parser accepts it, `-2` stops all head operations and a smaller value stops the process at start.

### `head_default_number_of_shards`

- **Value:** an integer from `1` to `65535`. An empty or incorrect value changes nothing.
- **Default:** `2`.
- **Effect:** sets the number of head shards that is used when the configuration file does not set `number_of_shards`.
- **Versions:** since `v0.5.0` (#129).
- **Use and risk:** the option has no effect if the configuration file sets `number_of_shards` to a value other than `0`. It also has no effect if the configuration file has a `remote_write_receivers` section without `number_of_shards`: the number of shards is then `2`. Prefer `number_of_shards` in the configuration file.

### `disable_commits_on_remote_write`

- **Value:** none.
- **Default:** each request to the remote write receiver (protobuf, stream and OTLP) commits the WAL of the head before the response.
- **Effect:** a request does not commit the WAL. The WAL is committed when a segment is full (`--storage.wal-max-samples_per_segment`) and on the timer `--storage.wal-commit-interval` (5 seconds by default). The timer does not commit a head that is younger than the interval.
- **Versions:** since `v0.5.0` (#122).
- **Use and risk:** use it when many small remote write requests cause too many WAL commits. Samples that a sender got a success response for can be lost if the process stops before the next commit.

### `enable_wal_writer_v2`

- **Value:** none.
- **Default:** new heads write WAL segments in format V1.
- **Effect:** new heads write WAL segments in format V2, which keeps the segment identifier in each segment. Heads that are already on disk keep their format. Prom++ reads the two formats with and without the option.
- **Versions:** since `v0.8.13` (#510).
- **Use and risk:** experimental. Do not use it in production unless the Prom++ team asks for it.

### `disable_shrink_shard_copier`

- **Value:** none.
- **Default (next line):** at head rotation, the new head gets the series of the old head, and the series index of the old head is shrunk. This decreases the memory peak while two heads are in memory.
- **Effect:** the series are copied without the shrink of the old head, as in the default mode of the 0.8 line.
- **Versions:** next line only (#439). The 0.8 line does not know this name; see [`shrink_shard_copier`](#shrink_shard_copier).
- **Use and risk:** use it only to exclude the shrink during the analysis of a problem with head rotation. Memory use at rotation increases.

### `shrink_shard_copier`

- **Value:** none.
- **Default (0.8 line):** at head rotation, the series are copied to the new head and the old head is not shrunk.
- **Effect:** turns on the shrink of the series index of the old head at rotation. This decreases the memory peak that occurs at each rotation (each 2 hours by default).
- **Versions:** `v0.8.0` to the end of the 0.8 line (#241). The next line does not know this name: the shrink is on by default there.

### `disable_unload_data_storage`

- **Value:** none.
- **Default (0.8 line):** Prom++ periodically (each 5 minutes) unloads from memory to disk the sample data of the active head that no query uses.
- **Effect:** the sample data stays in memory. Memory use increases.
- **Versions:** `v0.7.4` to the end of the 0.8 line (#230). The next line does not know this name: the unload is always on.

### `disable_auto_sharding_observe`

- **Value:** an optional boolean. A bare option means `true`. Set `false` or omit the option to keep observation enabled.
- **Default (next line):** Prom++ samples active-head resources and write workload and, in server mode, observes PromQL executions. It reports recommendations and why they were made, but never changes the shard count.
- **Effect:** stops observer sampling and its workload instrumentation. An invalid observer configuration still produces a warning.
- **Versions:** next line only. Remove the obsolete `enable_auto_sharding_observe` option; its presence, even with `false`, blocks the observer.

The observer reports an explicit nonzero `number_of_shards` in YAML as a pin, but still offers recommendations. The default receiver shard count and `head_default_number_of_shards` fallback are not pins. Observation does not change how Prom++ chooses the actual shard count.

The observer discards windows that cross a head swap or a detected configuration change. It cannot see the preparation of a scheduled rotation before the swap. If the sampler panics, it logs the failure, sets `prompp_auto_sharding_state{state="sampler_failed"}`, and stops making recommendations until restart. Prom++ continues to serve traffic.

### `enable_auto_sharding`

- **Value:** an optional boolean. A bare option means `true`.
- **Effect:** automatic shard changes are not supported. A `true` or invalid value blocks observation and logs a warning, but does not prevent Prom++ from starting. `false` has no effect; it does not disable observation.
- **Versions:** next line only.

### Auto-sharding observer settings

These `PROMPP_FEATURES` settings only affect observation and recommendations. Prom++ applies them as one startup configuration: an unknown `auto_sharding_` option or an invalid setting blocks the observer and logs a warning. Other features still apply. Use positive durations such as `500ms` or `2m`, and decimal integers. Counts must be positive, except where zero is explicitly allowed.

| Option | Default | Meaning |
|---|---|---|
| `auto_sharding_sample_interval` | `5s` | Time between samples. Must not exceed the maximum observation window. |
| `auto_sharding_window_min_duration` | `4.9s` | Minimum time covered by a usable observation window. |
| `auto_sharding_window_max_duration` | `30s` | Maximum time to accumulate evidence over a window. |
| `auto_sharding_window_max_staleness` | `1s` | Maximum accepted age of a resource snapshot. |
| `auto_sharding_window_min_calls` | `8` | Minimum append calls per window. |
| `auto_sharding_window_min_samples` | `2000` | Minimum appended samples per window. |
| `auto_sharding_min_shards` | `1` | Lower bound for recommendations, not the initial shard count. |
| `auto_sharding_max_shards` | Startup `GOMAXPROCS`, capped at `65535` | Upper bound for recommendations, not a limit on the actual shard count. |
| `auto_sharding_query_idle_policy` | `append_driven` | Use append evidence when query traffic is sparse. `hold` requires query evidence; `absolute_budget` permits windows with no queries. |
| `auto_sharding_min_query_calls` | `2` | Minimum calls for query evidence. |
| `auto_sharding_max_query_skew` | `100ms` | Maximum time difference between the query and resource snapshots. |
| `auto_sharding_query_p95_budget` | `500ms` | Absolute p95 query latency budget. |
| `auto_sharding_append_p95_budget` | `100ms` | p95 append latency threshold for detecting write pressure. |
| `auto_sharding_append_safety_p95_budget` | `1s` | p95 append latency ceiling for a safe recommendation. |
| `auto_sharding_down_append_p95` | `25ms` | p95 append latency limit for recommending fewer shards. |
| `auto_sharding_wait_p95` | `16ms` | p95 write admission wait threshold for detecting pressure. |
| `auto_sharding_down_wait_p95` | `5ms` | p95 write admission wait limit for recommending fewer shards. |
| `auto_sharding_pending_samples` | `32768` | Pending sample threshold for detecting pressure. |
| `auto_sharding_down_pending_samples` | `16384` | Pending sample limit for recommending fewer shards; accepts `0`. |
| `auto_sharding_up_windows` | `2` | Consecutive qualifying windows needed to recommend more shards. |
| `auto_sharding_down_windows` | `2` | Consecutive qualifying windows needed to recommend fewer shards. |
| `auto_sharding_min_reshard_interval` | `3s` | Minimum startup delay before a shard count recommendation is eligible. |
| `auto_sharding_min_available_bytes` | `268435456` (256 MiB) | Minimum available memory for recommendations. |
| `auto_sharding_max_rss_bytes` | No RSS ceiling | Maximum process resident memory for recommendations. |
| `auto_sharding_min_free_fds` | `64` | Minimum free file descriptors for recommendations. |
| `auto_sharding_max_retained_heads` | `6` | Maximum retained heads for recommendations; accepts `0`. |
| `auto_sharding_estimate_profile` | Unset | Path to a JSON calibration with measured shard counts, CPU budget and workload bounds. The observer estimates only within matching measured bounds while the calibration is valid. |

## Queries

| Option | Value | Lines |
|---|---|---|
| [`disable_instant_query_feature`](#disable_instant_query_feature) | none | next |
| [`enable_instant_query_feature`](#enable_instant_query_feature) | none | 0.8 |
| [`enable_rule_instant_select_cache`](#enable_rule_instant_select_cache) | none | both |
| [`enable_query_range_split`](#enable_query_range_split) | none | both |
| [`select_func_optimization`](#select_func_optimization) | list of modes | next |
| [`label_replace_cache_size`](#label_replace_cache_size) | integer | both |
| [`label_replace_regex_cache_size`](#label_replace_regex_cache_size) | integer | both |
| [`federation_split_families`](#federation_split_families) | integer | both |

### `disable_instant_query_feature`

- **Value:** none.
- **Default (next line):** a selection of the head that needs one point for each series (no step and no range, for example a plain selector in an instant query or in a rule) uses the instant query path. This path reads one sample for each series in one pass. Federation (`/federate`) always uses this path, with and without the option.
- **Effect:** such selections use the range path, as in the default mode of the 0.8 line.
- **Versions:** next line only (#439). The 0.8 line does not know this name; see [`enable_instant_query_feature`](#enable_instant_query_feature).
- **Use and risk:** use it only to exclude the instant path during the analysis of a query problem. Instant queries and rules use more CPU. [`enable_rule_instant_select_cache`](#enable_rule_instant_select_cache) has no effect.

### `enable_instant_query_feature`

- **Value:** none.
- **Default (0.8 line):** a selection of the head that needs one point for each series uses the range path. Federation (`/federate`) always uses the instant query path.
- **Effect:** turns on the instant query path, which reads one sample for each series in one pass. It decreases the CPU cost of instant queries and of rules without range functions.
- **Versions:** `v0.8.0` to the end of the 0.8 line (#376). The next line does not know this name: the path is on by default there.

### `enable_rule_instant_select_cache`

- **Value:** none.
- **Default:** each rule reads its selectors from the head.
- **Effect:** while Prom++ evaluates the main expressions of the rules of one group phase, it reuses the successful instant selections from the active head. The cache does not apply to API requests, to queries in alert templates, to the write batch of the group, to persisted blocks or to remote read. For static rule expressions, only the matcher sets that can repeat in the same phase go into the cache. The cache is reset between the parallel phase and the sequential phase. It is not shared between ticks or groups.
- **Versions:** since `v0.8.21` (#625). In the 0.8 line the cache works only together with [`enable_instant_query_feature`](#enable_instant_query_feature). In the next line it does not work together with [`disable_instant_query_feature`](#disable_instant_query_feature).
- **Use and risk:** use it for rule groups in which many rules read the same selectors. A repeated selection can return the first result for that selector and time window, even if a scrape or a different group added data to the window after the first read.

### `enable_query_range_split`

- **Value:** none.
- **Default:** the server ignores the `X-PromPP-Query-Split` request header.
- **Effect:** a client can split one range query of the HTTP API by the bounds of the persisted blocks. The server runs the sub-queries concurrently and merges the results. The result is equal to the result of the query without the split.
- **Versions:** since `v0.8.21` (#586).
- **Use and risk:** each sub-query takes a slot of `--query.max-concurrency` and has its own `--query.max-samples` limit while it runs. One split query can thus use more memory than the same query without the split.

The option alone does not split a query. The server splits only a request that has the header:

```
X-PromPP-Query-Split: query_range_split_parallelism=4,query_range_split_min_series=5000
```

| Header option | Default | Meaning |
|---|---|---|
| `query_range_split_parallelism` | 4 | Maximum number of sub-queries that run at the same time. The server lowers a larger value to 16. The value 1 turns the split off. |
| `query_range_split_merge_factor` | 1 | A sub-range shorter than this number of look-back windows is merged with its neighbour. |
| `query_range_split_min_blocks` | 4 | The query is not split if its data range touches fewer blocks. The head counts as one block. |
| `query_range_split_min_series` | 100 | The query is not split if its selectors match fewer series of the active head. |

An empty header value selects the defaults. A header value that is not correct gives the `400 bad_data` response.
Rules, alerts and instant queries are never split.

### `select_func_optimization`

- **Value:** one or more modes with `|` between them: `none`, `drop_point`, `new_point`, `cross`, `all`. Example: `select_func_optimization=drop_point|cross`. The modes are applied from left to right: `none` clears the selection, `all` selects each mode, the other names add a mode. An empty value or an unknown mode changes nothing and gives an `error` line.
- **Default:** `none`. The PromQL engine gets all samples and calculates each function.
- **Effect:** the head calculates a part of the PromQL function during the selection and gives fewer points to the engine:
  - `drop_point`: `min_over_time`, `max_over_time`, `last_over_time`, `changes`;
  - `cross`: the aggregations `sum`, `min`, `max` in range queries, if the selector matches 10 or more series (with a `by` grouping the threshold is higher and depends on the step);
  - `new_point`: no function uses this mode now.

  The head applies an optimization only if the step, the range and the scrape interval of the query make it cheaper. Subqueries and `without` aggregations are not optimized. Heads that are not active use only `drop_point`. Nothing is optimized if the global scrape interval is not set.
- **Versions:** next line only (#272). The 0.8 line does not know this name.
- **Use and risk:** experimental. Use it only on a test installation and compare the query results with the results without the option. The `prompp_querier_query_optimization_type_count` counter shows the number of selections for each `optimization_type`: `none`, `aggregation` (the `drop_point` mode) and `cross_series` (the `cross` mode).

### `label_replace_cache_size`

- **Value:** an integer, the maximum number of entries. `0` keeps the default. A negative value turns the cache off.
- **Default:** `65536`.
- **Effect:** sets the capacity of the cache of `label_replace` results (label sets). All queries share the cache.
- **Versions:** since `v0.8.17` (#537). Earlier releases have no cache.
- **Use and risk:** increase the value if the `prometheus_engine_label_replace_cache_*` metrics show many evictions. A larger cache uses more memory.

### `label_replace_regex_cache_size`

- **Value:** an integer, the maximum number of entries. `0` keeps the default. A negative value turns the cache off.
- **Default:** `128`.
- **Effect:** sets the capacity of the cache of compiled regular expressions of `label_replace`.
- **Versions:** since `v0.8.17` (#537).
- **Use and risk:** increase the value if rules and dashboards use more than 128 different `label_replace` expressions.

### `federation_split_families`

- **Value:** an integer, the maximum number of series in one metric family of a `/federate` response. A value of `0` or less keeps the default. An empty value changes nothing and gives an `error` line.
- **Default:** no limit. All series of one metric name go into one metric family.
- **Effect:** when a metric family gets this number of series, the server sends it and starts a new family with the same name.
- **Versions:** since `v0.7.3` (#222).
- **Use and risk:** use it when a metric has many series and the federation response uses too much memory on the server. The response then has more than one family with the same name. Prometheus and Prom++ parse such a response; a strict parser of the exposition format can reject it.

## Scrape and remote write receiver

| Option | Value | Lines |
|---|---|---|
| [`disable_new_sd_manager`](#disable_new_sd_manager) | none | next |
| [`disable_scraper_full_utf8`](#disable_scraper_full_utf8) | none | both |
| [`enable_skip_no_samples_series`](#enable_skip_no_samples_series) | none | both |

See also [`disable_commits_on_remote_write`](#disable_commits_on_remote_write).

### `disable_new_sd_manager`

- **Value:** none.
- **Default (next line):** the [service discovery manager](feature_flags.md#service-discovery-manager) keeps unchanged discoverers running across configuration reloads.
- **Effect:** Prom++ uses the legacy service discovery manager, which stops and restarts all discoverers on each configuration reload.
- **Versions:** next line only. This option is a temporary fallback.

### `disable_scraper_full_utf8`

- **Value:** none.
- **Default:** the scraper of the text formats (Prometheus and OpenMetrics) validates the UTF-8 encoding of the full scrape body before it parses the body.
- **Effect:** the scraper validates only the tokens that it reads: metric names, label names, label values and `HELP` text. It does not validate comments and other bytes. This is the behaviour of the releases before `v0.8.11`.
- **Versions:** since `v0.8.11` (#482).
- **Use and risk:** use it if a target that was scraped before `v0.8.11` now fails because of incorrect UTF-8 in a part of the body that is not a metric. Correct the target when possible.

### `enable_skip_no_samples_series`

- **Value:** none.
- **Default:** a remote write request (protobuf) that has a series with labels and without float samples is rejected with the error `Protobuf message has no samples for label set`.
- **Effect:** the receiver ignores such series and accepts the other series of the request.
- **Versions:** since `v0.8.13` (#506).
- **Use and risk:** use it for a sender that sends series without samples on purpose. The ignored series are not counted and not logged. A series that has only histograms or only exemplars is also a series without samples: the option drops it.

## Remote write

| Option | Value | Lines |
|---|---|---|
| [`default_sample_age_limit`](#default_sample_age_limit) | duration | both |
| [`disable_remote_write_http2`](#disable_remote_write_http2) | none | both |

### `default_sample_age_limit`

- **Value:** a Prometheus duration, for example `2h` or `30d`. An empty or incorrect value changes nothing and gives an `error` line.
- **Default:** `30d`.
- **Effect:** sets the `sample_age_limit` of each `remote_write` destination that does not set `queue_config.sample_age_limit` in the configuration file. Prom++ does not send samples older than this limit. If the storage retention is shorter than the limit of a destination (from this option or from the configuration file), the retention is used.
- **Versions:** since `v0.7.6` (#245).
- **Use and risk:** a small value limits the amount of old data that Prom++ sends after a long failure of the destination, and thus the load on the destination. The samples older than the limit are never sent to that destination.

### `disable_remote_write_http2`

- **Value:** none.
- **Default:** each `remote_write` destination uses the `enable_http2` value of its HTTP client configuration (`true` by default).
- **Effect:** the clients of all destinations use HTTP/1.1 only. The `enable_http2` value of a destination is ignored.
- **Versions:** since `v0.8.9` (#472).
- **Use and risk:** use it when a proxy or a receiver does not handle HTTP/2 correctly, or when requests fail on a dead HTTP/2 connection that stays in the pool.

## Blocks and mmap

| Option | Value | Lines |
|---|---|---|
| [`disable_block_manager`](#disable_block_manager) | none | next |
| [`enable_block_manager`](#enable_block_manager) | none | 0.8 |
| [`disable_block_compaction`](#disable_block_compaction) | none | both |
| [`enable_block_shard_labels`](#enable_block_shard_labels) | none | both |
| [`enable_madvise_random`](#enable_madvise_random) | none | both |
| [`enable_madvise_cold`](#enable_madvise_cold) | duration, optional | next |

Prom++ in server mode has two engines for persisted blocks:

- the **block manager**: the Prom++ engine that reads the blocks, applies the retention and compacts the blocks;
- the **legacy TSDB engine**: the Prometheus TSDB code that does the same work.

The head and the WAL are the same with the two engines.

### `disable_block_manager`

- **Value:** none.
- **Default (next line):** the block manager serves the persisted blocks.
- **Effect:** the legacy TSDB engine serves the persisted blocks.
- **Versions:** next line only (#439). The 0.8 line does not know this name; see [`enable_block_manager`](#enable_block_manager).
- **Use and risk:** use it only to go back to the legacy engine during the analysis of a problem with blocks, retention or compaction.

### `enable_block_manager`

- **Value:** none.
- **Default (0.8 line):** the legacy TSDB engine serves the persisted blocks.
- **Effect:** the block manager serves the persisted blocks.
- **Versions:** `v0.8.1` to the end of the 0.8 line (#389). The next line does not know this name: the block manager is the default there.

### `disable_block_compaction`

- **Value:** none.
- **Default:** the engine compacts the persisted blocks.
- **Effect:** the legacy TSDB engine does not compact the blocks. New blocks are written as before.
- **Versions:** since `v0.6.4` (#205).
- **Use and risk:** **the option has an effect only with the legacy TSDB engine.** It has no effect together with [`enable_block_manager`](#enable_block_manager) in the 0.8 line. In the next line it has an effect only together with [`disable_block_manager`](#disable_block_manager). Without compaction the number of blocks grows until the retention deletes them, and queries over long ranges become slower.

### `enable_block_shard_labels`

- **Value:** none.
- **Default:** the `meta.json` file of a new block has no shard labels.
- **Effect:** Prom++ writes the labels `shard_id` and `number_of_shards` into the Thanos section of `meta.json` of each new block. The labels do not become series labels and do not change query results. The block manager compacts only the blocks that have equal labels, thus the blocks of different shards are not merged.
- **Versions:** since `v0.8.9` (#397).
- **Use and risk:** the labels change the compaction only when the block manager is on. Blocks that were written before the option have no labels and are compacted as a separate group.

### `enable_madvise_random`

- **Value:** none.
- **Default:** Prom++ maps the index files and the chunk files of the blocks into memory with the default read-ahead of the kernel.
- **Effect:** Prom++ calls `madvise(MADV_RANDOM)` on each such mapping. The kernel then does not read ahead, and the page cache that is counted for the container grows more slowly after a restart.
- **Versions:** since `v0.8.11` (#489). The releases `v0.8.9` and `v0.8.10` always call `madvise(MADV_RANDOM)` and have no option (#427).
- **Use and risk:** use it when the working set of the container is too large after a restart. Without read-ahead, the number of disk read operations can increase on some storage types.

### `enable_madvise_cold`

- **Value:** an optional Prometheus duration, for example `2m`. An empty value selects `1m`. Values below `10s` are raised to `10s`. An invalid duration leaves the option off and logs an error.
- **Default:** off. Prom++ does not periodically mark mapped pages as cold.
- **Effect:** at each interval, Prom++ calls `madvise(MADV_COLD)` on mapped files tracked by the storage engine. Linux can reclaim their resident pages sooner under memory pressure. The call does not evict pages immediately.
- **Versions:** next line only. Requires Linux with `MADV_COLD` support. If the advice is unavailable, Prom++ logs a warning and leaves the option off.
- **Use and risk:** can reduce the container's reported working set. Queries may need to read reclaimed pages from disk again.

## Diagnostics and other

| Option | Value | Lines |
|---|---|---|
| [`enable_query_stage_metrics`](#enable_query_stage_metrics) | none | both |
| [`disable_coredumps`](#disable_coredumps) | none | both |
| [`enable_new_ui`](#enable_new_ui) | none | next |

### `enable_query_stage_metrics`

- **Value:** none.
- **Default:** Prom++ reports only the total duration of head queries (`prompp_querier_query_*_duration`).
- **Effect:** Prom++ also reports the duration and the count of each stage of a head query: `prompp_querier_query_stage_*` and `prompp_querier_query_shard_stage_*`, with the labels `source`, `operation` and `stage`.
- **Versions:** since `v0.8.17` (#543).
- **Use and risk:** use it to find the slow stage of head queries. The option adds a fixed set of series and a small cost to each query.

### `disable_coredumps`

- **Value:** none.
- **Default:** the core dump limit of the process comes from its environment.
- **Effect:** Prom++ sets the soft limit and the hard limit `RLIMIT_CORE` to `0` at start. The kernel then does not write a core dump when the process crashes. The option needs no privileges. It does nothing on Windows.
- **Versions:** since `v0.8.1` (#401).
- **Use and risk:** use it when core dumps fill the data volume. Remove it when the Prom++ team asks for a core dump of a crash.

### `enable_new_ui`

- **Value:** none.
- **Default:** the server shows the old web UI (the React application, home page `/graph`).
- **Effect:** the server shows the new web UI (the Mantine application of Prometheus 3, home page `/query`). The `/graph` path redirects to `/query`.
- **Versions:** next line only (#538). The 0.8 line does not know this name.
- **Use and risk:** the new UI does not yet do all that the old UI does.

## Removed options and names that never existed

Prom++ ignores these names. Remove them from `PROMPP_FEATURES`.

| Name | Status |
|---|---|
| `enable_cpp_metrics` | Was in `v0.8.2` only (#409). Since `v0.8.3` the collector of C++ metrics is always on (#411). |
| `unload_data_storage` | Was in `v0.6.0` to `v0.7.3` (#149). Since `v0.7.4` the unload is on by default (#230); see [`disable_unload_data_storage`](#disable_unload_data_storage). |
| `head_copy_series_on_rotate` | Was in `v0.5.0` to `v0.7.3` (#112). Since `v0.7.4` the series are copied at head rotation if the number of shards does not change (#230). |
| `enable_block_rotation` | Was never an option. |
