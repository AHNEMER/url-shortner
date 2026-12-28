# Postgres only

Baseline k6 run against Fold with PostgreSQL and no Redis cache. The API used `DATABASE_URL` only.

- Date: 26 Dec 2026
- Target: `http://localhost:8080`
- Tool: k6 v2.4.0
- Cache: off
- Script: `load test/loadtesting.js`

Redirects used `redirects: 0`, so k6 measured the 302 and did not follow it to the original site.

## Summary

| Case | Result | Requests | Req/s | p95 | Error rate |
|---|---|---:|---:|---:|---:|
| health | pass | 2 | 77.2 | 2.11 ms | 0% |
| invalid | pass | 6 | 895.0 | 1.04 ms | 0% |
| missing | pass | 41 | 1013.7 | 1.27 ms | 0% |
| expired | pass | 4 | 1.0 | 5.31 ms | 0% |
| shorten-reuse | pass | 17,183 | 855.7 | 7.81 ms | 0% |
| redirect-cold | pass | 11,025 | 364.3 | 7.46 ms | 0% |
| redirect-warm | pass | 11,027 | 359.4 | 7.42 ms | 0% |
| load | pass | 109,506 | 364.7 | 7.65 ms | 0% |
| mixed | pass | 34,537 | 286.9 | 10.14 ms | 0% |
| shorten-unique | pass | 4,941 | 164.5 | 17.32 ms | 0% |
| spike | pass | 49,139 | 751.6 | 8.43 ms | 0% |
| stress | pass, with stall | 586,297 | 154.7 | 120.41 ms | 0.004% |
| soak | stopped early | 182,893 iterations | — | — | — |

All completed cases met their p95 and error-rate thresholds. Soak was stopped at 13m48s of 45m.

## Correctness

### health

1 VU, 1 iteration. `GET /api/health` returned 200 and `{"status":"ok"}`. Health duration was 1.39 ms.

### invalid

1 VU, 1 iteration. All checks passed:

- empty URL → 400
- invalid host → 400
- `ftp://` scheme → 400
- bad JSON → 400
- `GET /api/shorten` → 405

### missing

1 VU, 20 iterations. Both the repeated code `zzzzzz` and random unknown codes returned 404 on every request. 20/20 for each check.

### expired

1 VU. A link created with `expiresInSeconds: 3` redirected with 302 while live, then returned 404 after expiry.

### shorten-reuse

25 VUs for 20s, plus a 40-request concurrent setup of one new URL. Every reuse and race request returned 200 and the same code. 8,571/8,571 for each race check. Shorten p95 was 7.81 ms.

## Load

### redirect-cold

20 VUs for 30s against 100 seeded links, with no prefetch. 10,924 redirects, all 302 with the correct `Location`. Redirect p95 was 7.47 ms.

### redirect-warm

Same shape as cold, after setup GETs each seeded link. 10,826 redirects, all passed. Redirect p95 was 7.44 ms.

Cold and warm were effectively the same. That is expected: this run did not use Redis, so every redirect still hit Postgres.

### load

Main benchmark. 20 VUs for 5 minutes, 95% Zipf redirects and 5% creates.

- 109,405 iterations, 364.7 req/s
- 103,877 redirects, p95 6.60 ms
- 5,528 creates, p95 13.84 ms
- Overall p95 7.65 ms, max 132.80 ms
- Error rate 0%

### mixed

16 VUs for 2 minutes, same 95/5 Zipf mix as `load`.

- 34,436 iterations, 286.9 req/s
- 32,704 redirects, p95 8.24 ms
- 1,732 creates, p95 17.57 ms
- Overall p95 10.14 ms
- Error rate 0%

### shorten-unique

10 VUs for 30s, a new URL on every iteration. 4,940 creates, all returned a 6-character code. Shorten p95 was 17.32 ms.

## Spike, stress, soak

### spike

Ramp 10 → 80 → 10 VUs over about 65s. 49,038 iterations, 751.6 req/s. Overall p95 8.43 ms. Error rate 0%.

### stress

Ramp 50 → 200 → 500 VUs. Thresholds still passed: overall p95 120.41 ms, failed requests 22 / 586,297 (0.004%).

This run is not a clean 4-minute stress result. k6’s scenario clock finished in 4m05s, but wall time was 1h03m because the machine stalled at high VU counts. Some requests waited up to about 59 minutes. Near the end the API logged Postgres `context deadline exceeded` on shorten and redirect. Median latency stayed low (16.46 ms), so most requests were still fast; the tail is the stall.

### soak

Configured for 12 VUs and 45 minutes. Stopped on request at 13m48s, 31% complete, after 182,893 iterations. No soak summary was kept.

## Notes

- Redis was running in Docker, but the Go API did not use it. This file is the Postgres-only baseline.
- `CACHE=on` was not run.
- Setup traffic, including health checks and seeded links, is included in request counts.
- Raw JSON summaries were deleted after this report was written.
