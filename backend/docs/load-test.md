# Load test: how to run it, and what it showed here

Two tools, the same browsing flow (age gate once, then feed, trending, search, a video detail and, when the API returns a signed stream, master, rendition playlist and first segment):
`go run ./cmd/loadtest` (no external tool; written for this repository) and `loadtest/k6-read.js` (needs k6). Thresholds of the k6 script: failed requests < 1 %, p95 feed 300 ms, detail 400 ms, search 600 ms, stream start 1500 ms.

```
# the API must trust X-Forwarded-For (TRUST_PROXY_HEADERS=true) so that each virtual user can have its own client IP
go run ./cmd/loadtest -base http://localhost:8080 -origin http://localhost:3000 -vus 100 -duration 2m -think 2s -xff
```
Without `-xff` all users share one IP and hit the per-IP limits (the age gate allows 30 verifications per IP and hour); in a first run 75 of 100 users were refused with 429 and the rest of their requests were refused by the age gate, so the numbers meant nothing.
Use a database with realistic volume: an empty one makes every query look fast.

## Problems found in the repository's own load test
- `loadtest/k6-read.js` requested `GET /videos/trending`; the route is `GET /trending`. Every iteration produced a 404, so the script could never have met its own "< 1 % failed" threshold against a correct API. Fixed.
- The same one-IP effect applies to the k6 script as written (all virtual users from one machine). Run it with distinct client IPs or raise the per-IP limits for the test environment.

## What was measured (sandbox: **1 CPU core** shared by the load generator, the API, PostgreSQL 16 and Redis; 3,000 creators, 24,000 published videos, `DB_MAX_CONNS=20`)
| Run | Result |
|---|---|
| one user, no concurrency, 20 s | detail 0.7 ms p50 (1.5 ms p95); feed 3.3 ms (5.1); trending 36.7 ms (43.6); search 201 ms (269) for the one-letter term used by the script |
| single searches by `curl` | 55-270 ms: 53 ms for a term that matches nothing, 75-95 ms for a term matching all 24,000 videos, 168 ms for a term matching 9,600 |
| 100 users, 2 s think time, 50 s | 19 req/s, **0.00 % failed**, no error in the API log; p95: detail 6.0 s, feed 3.5 s, search 14.3 s, trending 4.5 s |
| 100 users, no think time, 25 s | the same 18 req/s ceiling; p95 detail 8.6 s, feed 3.5 s, search 16.9 s |
What this does and does not say:
- On this machine the mixed read profile saturates at about 20 requests per second; beyond that **latency grows but nothing fails** (no 5xx, no timeouts, no errors logged): degradation is graceful.
- **Every latency threshold is broken here, and that proves nothing about production**: one core shared with the database cannot say how a real deployment behaves. The thresholds are **not validated**; run the tool on production-like hardware.
- **Search is the expensive path.** An unloaded search costs 55-270 ms of CPU at 24,000 videos while detail costs under 2 ms, so a few concurrent searches starve everything else on a small host. The query ranks and counts every match
  (`document @@ query OR title ILIKE '%term%'` ordered by rank), so broad terms cannot be cut short by an index; the cost grows with the catalogue.
- The anonymous read endpoints (feed, trending, search, detail) and the stream gateway have **no per-client rate limit in the application** (none found in `service/catalog.go` or `internal/stream`); that has to come from the proxy, CDN or WAF.
  Options to evaluate: a per-IP limit or short cache for search, a minimum term length, a cap on matches counted.
- Streaming was not part of the measured runs: the API here had no object storage configured (`STORAGE_*` unset), so detail returned no stream URL.
