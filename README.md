# Fold

A URL shortener with a React frontend, a Go API, and PostgreSQL.

See [PROJECT.md](PROJECT.md) for the folder structure and each component.

## Run with Docker

```bash
docker compose up --build
```

Open [http://localhost:5173](http://localhost:5173).

## Run locally

```bash
cd backend
go run ./cmd/api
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

Both services read `backend/.env`. The API uses `DATABASE_URL`, `REDIS_URL`, and `RABBITMQ_URL`. Analytics uses `DATABASE_URL` and `RABBITMQ_URL`, and listens on port 8081. Redis must be reachable on port 6379, and RabbitMQ on port 5672.

Open the Analytics view in the React app to see click counts. `GET /api/analytics` lists the 50 most opened short links, and `GET /api/analytics/{code}` returns hourly counts for one code.

Run tests from `backend` with `go test ./...`. They need Postgres and Redis. If RabbitMQ restarts, both services reconnect. Clicks that arrive while RabbitMQ is down may be lost. If analytics is stopped, redirects keep working and queued clicks are counted when it starts again.
