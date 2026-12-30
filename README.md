# Turf

Turf is a real-time shared 40×25 (1,000-block) territory capture web app.

## Core Concept

- **Board:** 40×25 shared grid (1,000 blocks).
- **Tile shield:** Each captured block is protected for **5 seconds** before it can be recaptured.
- **User cooldown:** Each player has a **600ms** cooldown between capture attempts.
- **Auth:** Opaque bearer tokens (`Authorization: Bearer <token>`) with only `SHA-256(token)` stored in Postgres (`users.token_hash`). No cross-site cookies and no query-string tokens.

## Architecture (Split Deploy)

- `backend/` — Go (`chi`, `pgx/v5`, `redis/go-redis/v9`) with PostgreSQL 16 and Redis 7 (targeted for Railway).
- `web/` — Vite + React + TypeScript + HTML5 `<canvas>` (targeted for Vercel).

## Local Setup

### 1. Start Postgres & Redis

```bash
docker compose up -d
```

### 2. Run the backend

```bash
cp .env.example .env
set -a && source .env && set +a
cd backend
go run ./cmd/server
```

Verify probes:

```bash
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
```

### 3. Run the frontend

```bash
cd web
cp .env.example .env.local
npm install
npm run dev
```

## Status

- **Phase 1 (Foundation):** Repo layout, local Docker Compose, Go config, advisory-locked Postgres migrations + idempotent 1,000-block seed, Redis client, anonymous bearer sessions, strict CORS + rate-limited session API, and minimal React shell.
