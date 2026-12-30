# Turf

A real-time shared **40×25 (1,000-block)** territory capture board.

- **Live demo:** pending deployment — add Vercel URL after deploy
- **Repository:** https://github.com/shankywho/Turf

## Core Rules

- **Zero-friction anonymous play:** Visitors connect immediately as read-only spectators; a session is minted lazily on first tile click or display-name edit (`POST /api/session`).
- **5-second capture shield:** Claiming a tile sets `locked_until = NOW() + 5s` (shown as a diagonal hatch and countdown bar). Unlocked tiles can be stolen by anyone.
- **600ms user cooldown:** Each player shares a 600ms cooldown across the board. Own-tile clicks return `ALREADY_OWNED` without extending the shield or burning cooldown.

## How It Works

```text
Browser (Vercel)                       Go Backend (Railway)
React + Vite + DPR <canvas>  ◄─WSS──►  chi + coder/websocket Hub
                             ◄─REST─►  Session & Catch-up API
                                            │            │
                                     pgx/v5 ▼            ▼ go-redis/v9
                                     PostgreSQL 16    Redis 7
                                     (source of       (Pub/Sub, Lua
                                      truth + seq)     guard, presence)
```

- **Go (`chi`, `pgx/v5`, `coder/websocket`, `go-redis/v9`):** Lightweight goroutine-per-connection WebSocket hub with native `-race` verification and clean graceful shutdown.
- **PostgreSQL 16:** Authoritative state (`blocks`, `users`, `board_meta`, `board_events`) with advisory-locked embedded migrations and an idempotent 1,000-block seed.
- **Redis 7:** Cross-replica `board:deltas` Pub/Sub fan-out, cluster-safe `{uid}` Lua capture guard (idempotency, cooldown, in-flight lock), and sorted-set multi-tab presence.
- **HTML5 `<canvas>` (React + Vite + TypeScript):** DPR-scaled 60 FPS board with on-demand `requestAnimationFrame` (zero idle ticks), anchored pan/zoom, keyboard navigation, and floating warm-paper HUD pills.

## Real-Time Updates & Conflict Resolution

- **Single-CTE atomic capture:** Each capture runs in one round-trip writeable-CTE query with strict lock order (`blocks` row `FOR UPDATE` → `board_meta` `id=1` only on success → `board_events` insert → conflict classification). PostgreSQL `NOW()` is the sole clock authority, avoiding `BIGSERIAL` commit-visibility gaps and deadlocks.
- **Subscribe-before-snapshot handshake:** New WebSockets register a buffer before reading a `REPEATABLE READ READ ONLY` snapshot (`seq`, 1,000 blocks, active owners only), send `snapshot`, and flush only buffered `delta` frames where `delta.seq > snapshot.seq`.
- **Dual ordering & catch-up:** The client applies tile updates immediately when `incoming.version > local.version`, while tracking `contiguousSeq` independently. An unresolved sequence gap after `~150ms` (or a `resync_check` after Redis reconnect) triggers serialized `GET /api/events?since=<seq>`; `410 Gone` forces a fresh snapshot reconnect. Client shield timers apply `clockOffsetMs = serverTimeMs - Date.now()`.
- **Redis Lua capture guard:** `acquire` checks `idem` *before* cooldown so retries replay cached ACKs instead of hitting `COOLDOWN`; `finalize` skips cooldown burn on game conflicts and deletes `PENDING` keys on infra errors. Redis errors fail closed with `SERVER_BUSY`.
- **Auth & security:** No cross-site cookies and no `?token=` query strings. Spectators authenticate via the first WS `auth` frame; only `SHA-256(token)` is stored in Postgres. Strict exact `Origin` allowlists gate both CORS and WS upgrades. Display names strip Unicode control/bidi characters server-side and render strictly as plain text.
- **Bug caught by live integration tests:** Commit `7d52acd` fixed `RequestLogger`'s `statusRecorder` stripping `http.Hijacker` (which caused `501` on `/ws` upgrades through the full `chi` router).

## Verification & Local Benchmarks

GitHub Actions (`.github/workflows/ci.yml`) runs `go vet`, `go build`, `go test -race -p 1 -count=1 ./...` against live Postgres 16 + Redis 7 services (unit, `miniredis` Lua, and 2-replica integration tests), plus `tsc --noEmit`, Vitest, and `vite build` for `web/`.

Measured locally with `backend/cmd/loadgen` (**50 bots, 10s, 700ms interval**):

| Mode | Sent | ACKs (ack/s) | Rejections | WS Errs | ACK RTT (p50 / p95 / max) | Remote Fan-Out (p50 / p95 / max) | Convergence |
| --- | ---: | ---: | --- | ---: | --- | --- | --- |
| `hotspot` (blocks `0..4`) | 651 | 10 (1.00) | 635 `LOCKED_BY_OTHER`, 6 `ALREADY_OWNED` | 0 | 2.71ms / 4.28ms / 6.04ms | n=460: 3.02ms / 6.41ms / 6.63ms | PASS (`seq=10`, `f1d027dd9080`) |
| `mixed` (70% hot, 30% spread) | 659 | 179 (17.90) | 475 `LOCKED_BY_OTHER`, 5 `ALREADY_OWNED` | 0 | 3.10ms / 5.71ms / 6.81ms | n=8522: 3.44ms / 6.08ms / 7.21ms | PASS (`seq=179`, `ea8ee5ef9527`) |

*Caveat:* Measured on **localhost Docker loopback (macOS arm64)** with a shared monotonic clock; cloud RTT will be higher. In `hotspot`, 10 ACKs is the theoretical ceiling for 5 tiles under 5s shields over 10s. Remote fan-out sample counts are slightly below `acks × 49` (`460/490`, `8522/8771`) because on loopback a remote delta can arrive before the sender goroutine finishes recording `ack.seq -> sendTime`.

## Key Trade-Offs

- **Split deploy + bearer tokens over same-origin cookies:** Avoids serverless WebSocket timeouts and Safari/Brave third-party cookie blocking at the cost of explicit CORS and WS first-frame auth plumbing.
- **Single `board_meta` sequence row over Kafka/sharding:** Guarantees a strict total order with zero extra infrastructure; global write throughput ceiling is more than sufficient for a 1,000-block board.
- **Redis fail-closed (`SERVER_BUSY`) over in-memory fallback:** Preserves cross-replica cooldown and idempotency invariants rather than silently diverging during a Redis outage.
- **Client-side leaderboard & bounded event log (`10,000` rows):** Computing top-5 owners over 1,000 cells client-side stays consistent with rendered state without extra DB `GROUP BY` load; stale clients beyond pruned history resync cleanly via `410`.
- **Deliberate non-goals:** No OAuth, chat, rooms, or fake bots. Solo reviewers can open a second tab to race in real time.

## Local Setup & Deploy Reference

```bash
# 1. Start Postgres 16 + Redis 7 (optional port overrides: POSTGRES_PORT, REDIS_PORT)
docker compose up -d

# 2. Run backend
cp .env.example .env && set -a && source .env && set +a
cd backend && go run ./cmd/server

# 3. Run frontend
cd web && cp .env.example .env.local && npm install && npm run dev

# 4. Run live integration tests
cd backend
TEST_DATABASE_URL="postgres://turf:turf@localhost:5432/turf?sslmode=disable" \
TEST_REDIS_URL="redis://localhost:6379/0" \
go test -race -p 1 -count=1 ./...

# 5. Run load generator (start backend with RATE_LIMIT_SESSION_PER_MIN=200)
cd backend && go run ./cmd/loadgen -bots 50 -duration 10s -mode mixed
```

- **Railway (`backend/` root directory):** Uses `backend/Dockerfile` + `backend/railway.toml` (`/readyz` healthcheck). Required env vars: `DATABASE_URL`, `REDIS_URL`, `ALLOWED_ORIGINS` (exact Vercel origin, no wildcard), `TRUST_PROXY=true`. Optional: `PORT`, `LOG_LEVEL`, `RATE_LIMIT_SESSION_PER_MIN`.
- **Vercel (`web/` root directory):** Uses `web/vercel.json` (SPA rewrite + security headers). Required env vars: `VITE_API_URL` (`https://...`), `VITE_WS_URL` (`wss://.../ws`).
