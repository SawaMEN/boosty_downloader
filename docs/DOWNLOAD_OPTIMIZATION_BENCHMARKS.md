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
