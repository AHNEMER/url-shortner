# Fold

Fold is a URL shortener. The React app accepts a long URL, the shortener stores a short code in PostgreSQL, and opening that code through the redirector sends the visitor to the original address. Each redirector keeps a small in-memory L1 cache, and Redis caches redirect lookups. RabbitMQ carries click events and new-link events to a separate analytics service so counting does not slow the redirect.

## Structure

```text
.
├── docker-compose.yml          # redis, rabbitmq, db, shortener, redirector, analytics, web, and datadog
├── .env                        # DD_API_KEY and DD_SITE for the Datadog agent
├── PROJECT.md                  # this file
├── README.md                   # local run notes
├── backend/
│   ├── Dockerfile              # builds shortener, redirector, or analytics from SERVICE
│   ├── cmd/
│   │   ├── shortener/
│   │   │   ├── main.go         # shorten, Postgres schema, Redis cache hygiene
│   │   │   ├── events.go       # RabbitMQ relay connection
│   │   │   ├── outbox.go       # outbox insert and confirmed relay
│   │   │   └── main_test.go    # concurrent shorten and outbox
│   │   ├── redirector/
│   │   │   ├── main.go         # redirect, L1 memory cache, Redis cache, Postgres lookup
│   │   │   ├── events.go       # RabbitMQ click publisher
│   │   │   └── main_test.go    # expiry and cache TTL
│   │   └── analytics/
│   │       ├── main.go         # analytics HTTP endpoints and event cleanup
│   │       ├── worker.go       # click and link consumers
│   │       └── main_test.go    # duplicate click and link events counted once
│   ├── internal/
│   │   └── clicks/
│   │       └── clicks.go       # shared Click event and queue declarations
│   ├── go.mod
│   ├── go.sum
│   ├── .env                    # local DATABASE_URL, REDIS_URL, RABBITMQ_URL
│   ├── .env.example
│   └── .dockerignore
├── frontend/
│   ├── Dockerfile
│   ├── nginx.conf              # serves the built UI and proxies API traffic
│   ├── index.html
│   ├── package.json
│   ├── vite.config.js
│   ├── public/
│   │   └── favicon.svg
│   └── src/
│       ├── main.jsx
│       ├── App.jsx             # shorten form and view switch
│       ├── Dashboard.jsx       # analytics list and hourly counts
│       └── index.css
└── load test/
    ├── loadtesting.js
    ├── postgress only.md
    ├── after Redis.md
    └── cache comparison.md
```

## Components

### `web` — React frontend

- Source: `frontend/`
- Local dev server: Vite on port 5173
- Compose: nginx serves the production build on port 5173
- Main UI: `frontend/src/App.jsx`
- Analytics UI: `frontend/src/Dashboard.jsx`
- Sends `POST /api/shorten` with `{ "url": "..." }`
- Shows the returned short URL, copy action, and the original address
- The Analytics view loads `GET /api/analytics` and `GET /api/analytics/{code}`

In local development, Vite proxies `/api/analytics` to `http://localhost:8081` and other `/api` traffic to `http://localhost:8080`. In Compose, nginx proxies `/api/analytics` to `analytics:8081`, other `/api/` traffic to `shortener:8080`, and six-character short codes to `redirector:8080`.

### `shortener` — Go link creator

- Source: `backend/cmd/shortener`
- Listens on port 8080, or `PORT` when that is set
- Reads `DATABASE_URL`, `REDIS_URL`, `RABBITMQ_URL`, and optional `PORT` from the environment or `backend/.env`
- Creates the `links` and `outbox` tables on startup if they are missing
- Removes duplicate permanent URLs, then creates `links_url_permanent`
- Drops Redis keys for removed duplicate codes and caps cache TTLs on startup
- A new link and its outbox row are written in one transaction. Returning an existing code does not write an outbox row
- A relay loop runs every second, publishes unsent outbox rows to the `links` queue, waits for the broker confirm, then sets `sent_at`
- Reconnects to RabbitMQ after a broker restart. Unsent outbox rows stay in Postgres until the relay can publish them

| Method | Path | Role |
|---|---|---|
| `GET` | `/api/health` | Checks the shortener, Postgres, and Redis |
| `POST` | `/api/shorten` | Validates a URL, stores a code, returns the short link |

### `redirector` — Go redirect service

- Source: `backend/cmd/redirector`
- Listens on port 8080, or `PORT` when that is set
- Compose runs 3 copies. Those copies have no host ports and no `container_name`
- Reads `DATABASE_URL`, `REDIS_URL`, `RABBITMQ_URL`, optional `CACHE`, and optional `PORT`
- Caches redirect lookups in process memory, then Redis under `link:{code}`, then Postgres
- Redis TTL is one hour, or the remaining link lifetime if that is shorter
- L1 TTL is the remaining Redis TTL, capped at 30 seconds, so an expired link does not linger in memory
- Set `CACHE=off` to skip L1 and Redis reads and writes during a redirect
- Publishes a click after a successful `GET /{code}` redirect, including an L1 hit. `HEAD` redirects without publishing
- Reconnects to RabbitMQ after a broker restart. Clicks that arrive while RabbitMQ is down may be lost

| Method | Path | Role |
|---|---|---|
| `GET` | `/api/health` | Checks the redirector, Postgres, and Redis |
| `GET` | `/{code}` | Redirects to the original URL and publishes a click |
| `HEAD` | `/{code}` | Redirects without publishing a click |

### `analytics` — Go analytics service

- Source: `backend/cmd/analytics`
- Listens on port 8081
- Reads `DATABASE_URL` and `RABBITMQ_URL`
- Creates `processed_events`, `link_clicks_hourly`, and `link_stats_daily` on startup if they are missing
- Adds `processed_events.processed_at` with `ALTER TABLE`
- Consumes click events, stores hourly counts, and serves the analytics endpoints
- Consumes `links` events and increments `link_stats_daily.created` for the link's Asia/Riyadh calendar day
- The links consumer runs on its own channel and restarts with the clicks consumer after a reconnect
- Deletes `processed_events` rows older than 7 days
- If this service is stopped, redirects still work and events wait in the `clicks` and `links` queues

| Method | Path | Role |
|---|---|---|
| `GET` | `/api/analytics` | Lists the 50 most opened short links with click totals |
| `GET` | `/api/analytics/{code}` | Returns hourly click counts for a short code |

Daily created-link counts are stored in `link_stats_daily`. There is no HTTP endpoint for them yet.

### `clicks` — shared package

- Source: `backend/internal/clicks`
- `Click` is the event body: `event_id`, `code`, `at`
- `DeclareQueues` creates `clicks`, `clicks.dead`, and `links`
- The shortener relay, redirector publisher, and analytics worker import this package

Short codes are six characters. Repeating the same permanent URL returns the existing code. Concurrent shortens of that URL keep one row because of `links_url_permanent`.

`POST /api/shorten` accepts an optional `expiresInSeconds`. When it is omitted, `expires_at` stays `NULL` and the link does not expire.

### `db` — PostgreSQL

- Image: `postgres:17`
- Database: `dev_db`
- User: `ahmed`
- Port: 5432
- Source of truth for short links, outbox events, click totals, and daily created-link counts
- The shortener owns `links` and `outbox`. Analytics owns `processed_events`, `link_clicks_hourly`, and `link_stats_daily`, and reads `links` for the dashboard and daily counts

Compose keeps Postgres data in the `fold_pgdata` volume.

### `redis` — cache

- Image: `redis:8`
- Port: 6379
- Holds redirect lookups only
- Key: `link:{code}`
- Value: the original URL
- TTL is one hour, or the remaining time until `expires_at` if that is shorter
- Existing keys with no expiry, or with a TTL longer than one hour, are capped on shortener startup
- `CACHE=off` leaves L1 and Redis unused for redirects

### `datadog` — container logs

- Image: `registry.datadoghq.com/agent:7`
- Reads `DD_API_KEY` and `DD_SITE` from the Compose `.env` file
- Collects logs from the Compose containers and sends them to Datadog
- Git ignores `.env`

### `rabbitmq` — click and link events

- Image: `rabbitmq:4-management`
- AMQP port: 5672
- Management UI: 15672
- Queue: `clicks`
- Dead-letter queue: `clicks.dead`
- Queue: `links`
- A successful `GET` redirect publishes `{ event_id, code, at }`
- The analytics worker writes each click into `processed_events` and `link_clicks_hourly`
- A new link is stored with an outbox row. The shortener relay publishes `{ event_id, code }` to `links`
- The analytics worker writes each link event into `processed_events` and increments `link_stats_daily`
- The same `event_id` is counted once
- The shortener, redirector, and analytics service reconnect if RabbitMQ restarts
- Clicks during a RabbitMQ outage may be lost
- New-link events stay in `outbox` until RabbitMQ confirms them
- If analytics is down, published clicks and link events stay in their queues until it starts again
- Rows in `processed_events` older than 7 days are deleted every hour

## Database structure

PostgreSQL database `dev_db` stores links, outbox events, and analytics.

```sql
CREATE TABLE links (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  code       text NOT NULL UNIQUE,
  url        text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz            -- NULL = never expires
);

CREATE TABLE outbox (
  id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  event_id text  NOT NULL,
  payload  jsonb NOT NULL,
  sent_at  timestamptz
);

CREATE TABLE processed_events (
  event_id     text PRIMARY KEY,
  processed_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE link_clicks_hourly (
  code   text NOT NULL,
  hour   timestamptz NOT NULL,
  clicks bigint NOT NULL,
  PRIMARY KEY (code, hour)
);

CREATE TABLE link_stats_daily (
  day     date PRIMARY KEY,
  created bigint NOT NULL
);

CREATE UNIQUE INDEX links_url_permanent
ON links (md5(url)) WHERE expires_at IS NULL;
```

### `links`

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | `bigint` | no | identity | Row id |
| `code` | `text` | no | | Unique short code used in `/{code}` |
| `url` | `text` | no | | Original URL |
| `created_at` | `timestamptz` | no | `now()` | When the row was inserted |
| `expires_at` | `timestamptz` | yes | `NULL` | Expiry time. `NULL` means the link never expires |

| Constraint or index | Columns | Purpose |
|---|---|---|
| `links_pkey` | `id` | Primary key |
| `links_code_key` | `code` | Unique short code |
| `links_url_permanent` | `md5(url)` where `expires_at IS NULL` | One permanent code per URL |

Redirects only use a row when `expires_at` is `NULL` or still in the future. Permanent-link lookup uses `md5(url) = md5($1) AND url = $1 AND expires_at IS NULL`.

### `outbox`

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | `bigint` | no | identity | Row id |
| `event_id` | `text` | no | | UUID of the new-link event |
| `payload` | `jsonb` | no | | `{ event_id, code }` published to the `links` queue |
| `sent_at` | `timestamptz` | yes | `NULL` | When RabbitMQ confirmed the publish. `NULL` means the relay still needs to send it |

### `processed_events`

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `event_id` | `text` | no | | UUID of a click or new-link event. Stops the same event from being counted twice |
| `processed_at` | `timestamptz` | no | `now()` | When the event was stored. Rows older than 7 days are deleted |

### `link_clicks_hourly`

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `code` | `text` | no | | Short code that was opened |
| `hour` | `timestamptz` | no | | Hour bucket, truncated from the click time |
| `clicks` | `bigint` | no | | Number of clicks in that hour |

| Constraint or index | Columns | Purpose |
|---|---|---|
| `link_clicks_hourly_pkey` | `code`, `hour` | One counter per code per hour |

### `link_stats_daily`

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `day` | `date` | no | | Calendar day in Asia/Riyadh, taken from the link `created_at` |
| `created` | `bigint` | no | | Number of new links created that day |

| Constraint or index | Columns | Purpose |
|---|---|---|
| `link_stats_daily_pkey` | `day` | One created-link counter per day |

Redis is a cache, not a second source of truth:

| Key | Type | Value | TTL |
|---|---|---|---|
| `link:{code}` | string | original URL | 1 hour, or the remaining time until `expires_at` if shorter |

Each redirector also keeps up to 10,000 of those URLs in memory. L1 entries expire with the remaining Redis TTL, or after 30 seconds if Redis has longer left.

## How a request moves

1. The browser loads the React page.
2. The form posts the long URL to `/api/shorten` on the shortener.
3. If that URL already has a live code, the shortener returns the existing code.
4. If the link is new, the shortener writes `code`, `url`, and `expires_at` to `links` and writes an outbox row in the same transaction.
5. The page shows the short URL.
6. The shortener relay publishes unsent outbox rows to the `links` queue. Analytics increments `link_stats_daily` for that Riyadh day. A repeated `event_id` is ignored.
7. Opening the short URL hits the redirector. Unless `CACHE=off`, it looks up the code in L1 first, then `link:{code}` in Redis. On a miss it reads Postgres, stores the URL in Redis with a TTL, copies it into L1 with a short TTL, then redirects. An L1 hit still publishes a click.
8. After a successful `GET` redirect, the redirector publishes a click event to RabbitMQ. If RabbitMQ is down, that click may be lost.
9. The analytics service stores the click and increments `link_clicks_hourly`. A repeated `event_id` is ignored. If analytics is stopped, the click stays queued.
10. The Analytics dashboard reads `GET /api/analytics` and `GET /api/analytics/{code}` from the analytics service.

## Run with Compose

Stop anything already using ports 5173, 8080, 8081, 5432, 6379, 5672, or 15672. Compose maps 8080 to the shortener. The three redirector copies stay on the Compose network. Put `DD_API_KEY` and `DD_SITE` in `.env` next to `docker-compose.yml` so the Datadog agent can start.

The backend image builds `./cmd/${SERVICE}`. Compose builds `shortener` by default, `redirector` with `SERVICE=redirector`, and `analytics` with `SERVICE=analytics`.

```bash
docker compose up --build
```

Then open [http://localhost:5173](http://localhost:5173).

```bash
docker compose down
```

## Run locally

Postgres must be reachable at `localhost:5432`, Redis at `localhost:6379`, and RabbitMQ at `localhost:5672`. The Go services read `backend/.env`. Stop Compose app containers first if they already use ports 8080, 8081, or 5173.

```bash
cd backend
go run ./cmd/shortener
```

```bash
cd backend
PORT=8082 go run ./cmd/redirector
```

```bash
cd backend
go run ./cmd/analytics
```

```bash
cd frontend
npm install
npm run dev
```

The shortener and redirector both default to port 8080, so a local redirector needs `PORT=8082`. Vite currently proxies `/api` to the shortener on 8080 and does not proxy six-character codes to the redirector.

Shortener and redirector tests need Postgres and Redis. Analytics tests need Postgres:

```bash
cd backend
go test ./...
```
