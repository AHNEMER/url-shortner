# Cache comparison

Fair A/B on the same API build. The only switch was `CACHE=off` versus `CACHE=on`. Redis reads and writes in lookup were skipped when `CACHE=off`.

- Date: 27 Dec 2026
- Target: `http://localhost:8080`
- Tool: k6 v2.4.0
- Cases: `load` for 5 minutes, then `stress` ramping to 500 VUs
- Hit rate: Redis `keyspace_hits / (hits + misses)` after `CONFIG RESETSTAT`
- Postgres CPU: `docker stats postgres-db`

`load` still sleeps 50 ms between iterations, so req/s stays near 380 even when redirects get faster. p95, hit rate, and Postgres CPU are the useful comparison.

## Summary

| Run | Result | Req/s | Overall p95 | Redirect p95 | Hit rate | Postgres CPU avg / max |
|---|---|---:|---:|---:|---:|---:|
| load, CACHE=off | pass | 382.2 | 3.68 ms | 2.42 ms | 0% | 41.8% / 58.0% |
| load, CACHE=on | pass | 385.0 | 3.06 ms | 2.08 ms | 99.90% | 31.5% / 55.1% |
| stress, CACHE=off | finished, stalled | 419.3 | 130.33 ms | 116.18 ms | 0% | 159.8% / 2083.9% |
| stress, CACHE=on | aborted at 50 VUs | 118.8 | 516.92 ms | 462.52 ms | 97.59% | 189.7% / 689.2% |

## load, 5 minutes, 20 VUs

Both runs passed. Redis was flushed before each run.

### CACHE=off

- 114,609 iterations, 382.2 req/s
- 108,910 redirects, p95 2.42 ms
- 5,699 creates, p95 7.05 ms
- Overall p95 3.68 ms, error rate 0%
- Redis hits 0, misses 0
- Postgres CPU average 41.8%, max 58.0%

### CACHE=on

- 115,406 iterations, 385.0 req/s
- 109,666 redirects, p95 2.08 ms
- 5,740 creates, p95 5.96 ms
- Overall p95 3.06 ms, error rate 0%
- Redis hits 109,558, misses 108, hit rate 99.90%
- Postgres CPU average 31.5%, max 55.1%

With cache on, redirect p95 fell from 2.42 ms to 2.08 ms, and average Postgres CPU fell from 41.8% to 31.5%. Throughput barely moved because the script is still pacing.

## stress, ramp to 500 VUs

These two runs are not a clean latency comparison. Both overloaded this laptop.

### CACHE=off

k6’s scenario clock finished in 4m05s, but wall time was about 20 minutes. 494,100 iterations. Overall p95 was 130.33 ms, but the average was 765 ms and the max was about 900 seconds. 1,381 redirects and 130 creates failed. Error rate stayed under 1%, so the abort thresholds did not fire. Redis hits and misses were 0. Postgres CPU average 159.8%, max 2083.9%. The API logged Postgres timeouts.

### CACHE=on

The run aborted after about 38 seconds, still near 50 VUs, because overall p95 crossed 500 ms. 4,419 iterations completed. Overall p95 516.92 ms. Hit rate 97.59% (4,131 hits, 102 misses). Postgres CPU average 189.7%, max 689.2%.

Cache-on stress did not get far enough to compare with the cache-off 500 VU ramp.

## Shorten path

Permanent shorten already selects the existing code first, then inserts with `ON CONFLICT DO NOTHING` and selects again on a race. The slower create numbers from the earlier Redis report came from comparing different API versions and shorter runs, not from an insert-first reuse path.

## Notes

- `CACHE=off` was confirmed: a redirect left no `link:{code}` key in Redis.
- RabbitMQ click publishing stayed on for every run.
- Setup traffic is included in request counts.
- Raw JSON summaries were deleted after this report was written.
