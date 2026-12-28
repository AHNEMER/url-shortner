# After Redis

k6 run against Fold with PostgreSQL and Redis. Redirects look up `link:{code}` in Redis first, then fall back to Postgres.

- Date: 27 Dec 2026
- Target: `http://localhost:8080`
- Tool: k6 v2.4.0
- Cache: on
- Script: `load test/loadtesting.js` with `QUICK=1`
- Suite wall time: about 6 minutes

This run stayed short on purpose. `load` ran for 60s instead of 5m, `soak` for 90s instead of 45m, and `stress` stopped at 50 VUs instead of ramping to 500. A watchdog was set on every case so a stall could not run for an hour.

Redirects used `redirects: 0`, so k6 measured the 302 and did not follow it to the original site. Redis was flushed before `redirect-cold`.

## Summary

| Case | Result | Requests | Req/s | p95 | Error rate |
|---|---|---:|---:|---:|---:|
| health | pass | 2 | 42.0 | 6.80 ms | 0% |
| invalid | pass | 6 | 376.4 | 3.08 ms | 0% |
| missing | pass | 41 | 620.9 | 1.89 ms | 0% |
| expired | pass | 4 | 1.0 | 6.42 ms | 0% |
| shorten-reuse | pass | 6,031 | 593.6 | 34.20 ms | 0% |
| redirect-cold | pass | 5,490 | 350.6 | 7.83 ms | 0% |
| redirect-warm | pass | 5,562 | 353.7 | 7.88 ms | 0% |
| load | pass | 21,949 | 362.6 | 9.28 ms | 0% |
| mixed | pass | 8,809 | 287.7 | 10.25 ms | 0% |
| shorten-unique | pass | 1,996 | 132.5 | 31.98 ms | 0% |
| spike | pass | 14,290 | 402.1 | 10.97 ms | 0% |
| stress | pass | 27,250 | 538.7 | 9.74 ms | 0% |
| soak | pass | 19,949 | 220.2 | 9.82 ms | 0% |

Every case finished and met its p95 and error-rate thresholds. No watchdog kill was needed.

## Correctness

### health

1 VU, 1 iteration. `GET /api/health` returned 200 and `{"status":"ok"}`. Health now pings Postgres and Redis. Health duration was 4.35 ms.

### invalid

1 VU, 1 iteration. All checks passed:

- empty URL → 400
- invalid host → 400
- `ftp://` scheme → 400
- bad JSON → 400
- `GET /api/shorten` → 405

### missing

1 VU, 20 iterations. The repeated code `zzzzzz` and random unknown codes all returned 404. 20/20 for each check. There is no negative cache, so unknown codes still reach Postgres.

### expired

1 VU. A link created with `expiresInSeconds: 3` redirected with 302 while live, then returned 404 after expiry. Redis stores expiring links with the remaining TTL, so the cached copy did not keep the link alive.

### shorten-reuse

25 VUs for 10s, plus a 40-request concurrent setup of one new URL. Every reuse and race request returned 200 and the same code. 2,995/2,995 for each race check. Shorten p95 was 34.09 ms.

## Load

### redirect-cold

Redis was empty. 20 VUs for 15s against 100 seeded links, with no prefetch. 5,389 redirects, all 302 with the correct `Location`. Redirect p95 was 7.83 ms.

### redirect-warm

Same shape as cold, after setup GETs each seeded link and fills Redis. 5,361 redirects, all passed. Redirect p95 was 7.93 ms.

Cold and warm were close on this machine. Local Postgres redirects were already a few milliseconds, so a Redis hit did not change p95 much at 20 VUs.

### load

20 VUs for 60s, 95% Zipf redirects and 5% creates.

- 21,848 iterations, 362.6 req/s
- 20,752 redirects, p95 6.92 ms
- 1,096 creates, p95 22.04 ms
- Overall p95 9.28 ms, max 45.81 ms
- Error rate 0%

### mixed

16 VUs for 30s, same 95/5 Zipf mix as `load`.

- 8,708 iterations, 287.7 req/s
- 8,275 redirects, p95 6.55 ms
- 433 creates, p95 21.93 ms
- Overall p95 10.25 ms
- Error rate 0%

### shorten-unique

10 VUs for 15s, a new URL on every iteration. 1,995 creates, all returned a 6-character code. Shorten p95 was 31.98 ms. Creates still write Postgres and do not use the redirect cache.

## Spike, stress, soak

### spike

Ramp 10 → 40 → 10 VUs over about 35s. 14,189 iterations, 402.1 req/s. Overall p95 10.97 ms. Error rate 0%.

### stress

Ramp to 50 VUs over about 50s. 27,149 iterations, 538.7 req/s. Overall p95 9.74 ms, max 78.09 ms. Error rate 0%. This run did not stall.

### soak

12 VUs for 90s. 19,848 iterations, 220.2 req/s. 18,825 redirects and 1,023 creates, all passed. Overall p95 9.82 ms. Error rate 0%.

## Comparison with Postgres only

The earlier Postgres-only report used longer cases, so request counts are not comparable. Latency and correctness are.

| Case | Postgres only p95 | After Redis p95 |
|---|---:|---:|
| load | 7.65 ms | 9.28 ms |
| mixed | 10.14 ms | 10.25 ms |
| redirect-cold | 7.46 ms | 7.83 ms |
| redirect-warm | 7.42 ms | 7.88 ms |
| spike | 8.43 ms | 10.97 ms |
| stress | 120.41 ms, stalled | 9.74 ms, 50 VU cap |

On this laptop Redis did not lower redirect p95 versus the Postgres-only baseline. The useful Redis result here is correctness: cache fill, expiry, and a short stress run that stayed healthy. Creates were slower in the Redis run, which matches the extra Redis ping on health and the still-Postgres write path.

## Notes

- The API was already running with `REDIS_URL=redis://localhost:6379`.
- A probe confirmed Redis had no key before the first redirect and stored the original URL after it.
- Setup traffic, including health checks and seeded links, is included in request counts.
- Raw JSON summaries were deleted after this report was written.
