# CI: compilation and parallel test execution

Baseline: successful run 46190383006, serial tests job 372 s; race tests 208 s,
separate CLI rehearsal 32 s, redundant Docker build 46 s, install Docker 77 s.

- Compile the static main binary once per target architecture; compatibility
  dbcheck names are identical copies, no second compilation.
- Compile the race-instrumented server test executable once; run four disjoint
  deterministic shards and reuse it for physical ENOSPC checks.
- Run vet, UI, Python, benchmarks and build jobs concurrently. All checks remain
  required for the successful CI workflow. Docker build remains part of the
  Docker installation smoke test; repeated standalone build removed.
- Browser, Debian and native installation tests reuse CI release artifacts.
- Publishing downloads artifacts only from the successful same-repository main
  push, checks hashes, verifies identical aliases, checks current main SHA and
  updates the existing dev release; no rebuild after testing.
- Cache Docker Go modules and compiler outputs using BuildKit.
- Native install/update avoid downloading the alias twice when hashes match.
  Legacy releases and old installer/update commands retain compatibility.

Timing improvement must be measured after successful execution. GitHub runners
can queue, and parallel jobs may increase simultaneous runner usage. No test
or password-hash work factor has been reduced.
