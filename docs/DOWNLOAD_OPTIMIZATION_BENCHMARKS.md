# Download interface optimization benchmarks

The benchmark suite compares both implementations using the same synthetic
records and actual durable JSON storage. It is not a measurement of a
particular VPS, network connection or physical SSD lifetime.

- **JobSnapshotComparison:** 64, 512 and 2048 jobs across two owners; compares
  detached inventory/sorting/encoding with the verified owner cache. Identical
  JSON bytes and ETags are required. The large case exceeds the cache row
  limit. The benchmark reports elapsed time, bytes allocated and allocations
  per operation, as well as serialized JSON size.
- **ArchiveProgressPersistence:** 100 and 1000 existing jobs plus one active
  job with 64 completed files; compares 64 synchronous intermediate writes
  with file-count batching. Both perform the same final durable commit.
  Synthetic equal completion timestamps isolate batching from network delays.
  Expected persistence attempts per operation: 65 versus 5 (including the
  final commit). Fixture setup and final-state verification are excluded
  from timing.
- **ConditionalSnapshotResponseBodyBytes:** verifies complete HTTP 200 JSON
  and an empty HTTP 304 response body. Headers still consume bandwidth.

Run the comparisons:

```sh
go test ./internal/server -run '^$' -bench '^BenchmarkJobSnapshotComparison$' -benchtime=100x -benchmem -count=3
go test ./internal/server -run '^$' -bench '^BenchmarkArchiveProgressPersistence$' -benchtime=1x -benchmem -count=3
go test ./internal/server -run '^TestConditionalSnapshotResponseBodyBytes$' -v
```

CI publishes raw measurements as the download-optimization-benchmarks
artifact and in the benchmark job summary. Compare medians on the same
runner; allocation metrics are not total resident memory, and elapsed time
is not CPU utilization. Real browser and CDN workload measurements remain
separate.

## Baseline measurements, 2026-12-12

CI run [49014277210](https://github.com/SawaMEN/boosty_downloader/actions/runs/49014277210),
commit 256d9ed, AMD EPYC 9V45, linux/amd64. Median of three runs.
All 17 CI jobs passed; Dev binaries published.

| Inventory | Uncached ns/op | Verified ns/op | Uncached B/op | Verified B/op |
|---:|---:|---:|---:|---:|
| 64 | 74892 | 39324 | 96657 | 33792 |
| 512 | 611892 | 248854 | 871645 | 270336 |
| 2048 | 2589260 | 2150282 | 3962641 | 1703759 |

The 2048-row case is outside the cache limits; the improvement there
comes from the owner-only projection rather than cache reuse.

| Existing jobs | Per-file ns/op | Batched ns/op | Writes before | Writes after |
|---:|---:|---:|---:|---:|
| 100 | 71799631 | 4445169 | 65 | 5 |
| 1000 | 406946229 | 27588438 | 65 | 5 |

These are operation-level measurements, not end-to-end CDN throughput,
process RSS, or physical storage wear. The next comparison replaces
reflection with the existing schema-audited typed job comparator; the
SQL parity guard and detached record copies are unchanged.
