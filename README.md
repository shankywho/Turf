# Turf

A real-time shared **40×25 (1,000-block)** territory capture board. Click a tile to claim it. Everyone connected sees the change live.

Go · PostgreSQL 16 · Redis 7 · React · TypeScript · Canvas

- **Live demo:** https://turf-web-psi.vercel.app
- **API:** https://turf-api-v4ik.onrender.com
- **Repository:** https://github.com/shankywho/Turf

## Contents

- [Game rules](#game-rules)
- [Architecture](#architecture)
- [How a capture works](#how-a-capture-works)
- [Staying in sync](#staying-in-sync)
- [Data model](#data-model)
- [API](#api)
- [Security](#security)
- [Run locally](#run-locally)
- [Configuration](#configuration)
- [Testing and benchmarks](#testing-and-benchmarks)
- [Deploy](#deploy)
- [Design trade-offs](#design-trade-offs)

## Game rules

| Rule | Behavior |
| --- | --- |
| Anonymous play | Visitors start as read-only spectators. A session is created on the first tile click or name edit (`POST /api/session`). |
| Capture shield | A claimed tile is locked for **5s** (diagonal hatch and countdown bar). After that, anyone can take it. |
| Cooldown | Each player has a **600ms** cooldown across the whole board. |
| Own tile | Clicking your own tile does not extend the shield or burn cooldown. |
| Rejected capture | A game conflict (locked, stale) does not burn cooldown. |
| Display name | 1 to 20 characters. |

**Controls:** click to capture, drag to pan, scroll or pinch to zoom. Keyboard: arrows select, `Enter` or `Space` captures, `+` / `-` zoom, `0` fits, `Escape` clears.

## Architecture

```mermaid
flowchart TD
  subgraph Browser["Browser (Vite + React)"]
    Canvas["BoardCanvas and HUD"]
    Store["BoardStore"]
    Client["WSClient and REST client"]
    Canvas <--> Store
    Store <--> Client
  end

  subgraph Replica["Go backend replica (stateless, run one or more)"]
    API["chi HTTP API"]
    Hub["ws.Hub"]
    Service["game.Service"]
    Repo["game.Repository and session.Store"]
    BG["Presence heartbeat and event pruning"]
    Hub --> Service
    Hub --> Repo
    API --> Repo
    Service --> Repo
    BG --> Repo
  end

  PG[("PostgreSQL 16: source of truth")]
  Redis[("Redis 7: guard, pub/sub, presence, rate limit")]

  Client <-->|"WebSocket /ws"| Hub
  Client -->|"REST /api"| API
  Repo <--> PG
  Service -->|"acquire and finalize"| Redis
  Service -->|"publish delta"| Redis
  API -->|"publish profile_updated, rate limit"| Redis
  Redis -->|"fan out to every replica"| Hub
  BG <--> Redis
```

**PostgreSQL owns the board.** Redis only coordinates: it can be flushed without losing any tile, user or event.

| Layer | Choice | Why |
| --- | --- | --- |
| Frontend | React 18, TypeScript 5.6, Vite 6 | Static bundle, typed wire contracts, no SSR needed |
| Rendering | DPR-scaled `<canvas>`, on-demand `requestAnimationFrame` | No 1,000-node DOM, no frames while idle |
| HTTP | Go 1.26, `chi` v5, `log/slog` | Small stateless server with a built-in race detector |
| WebSockets | `coder/websocket` | `context.Context` support |
| Database | PostgreSQL 16, `pgx` v5, raw SQL | Row locks, single-statement atomic writes, MVCC snapshots |
| Coordination | Redis 7, `go-redis` v9, Lua scripts | Cross-replica cooldown, idempotency and fan-out without Kafka |

### Repository layout

```text
backend/
  cmd/server/          process wiring and graceful shutdown
  cmd/loadgen/         WebSocket load and convergence tester
  internal/game/       capture SQL, snapshot, events, names, colors
  internal/ws/         hub, per-client pumps, origin check
  internal/http/       REST handlers and middleware
  internal/rediscoord/ Lua guard, pub/sub bus, presence
  internal/session/    anonymous users and bearer tokens
  internal/protocol/   wire messages and game constants
  internal/db/         connections and embedded migrations
  internal/integration/ two-replica tests
web/src/
  components/          board canvas and HUD
  state/boardStore.ts  client state and ordering rules
  lib/                 WebSocket client, REST, viewport, animations
```

## How a capture works

```mermaid
sequenceDiagram
  participant C as Client
  participant S as Replica
  participant R as Redis
  participant P as PostgreSQL

  C->>S: capture (clientReqId, blockId, expectedVersion)
  S->>R: acquire
  alt retry, cooldown or already in flight
    R-->>S: cached reply or refusal
    S-->>C: cached ack or capture_rejected
  else acquired
    S->>P: one atomic SQL statement
    alt success
      P-->>S: new seq and version
      S->>R: finalize, arm cooldown, cache ack
      S->>R: publish delta
      S-->>C: capture_ack
      R-->>S: delta, delivered to all replicas and clients
    else conflict
      P-->>S: reason and current tile state
      S->>R: finalize, no cooldown
      S-->>C: capture_rejected
    end
  end
```

**One statement does the whole capture.** A writeable CTE locks the `blocks` row `FOR UPDATE`, updates it only if you do not already own it, the shield has expired and the version matches, increments `board_meta.current_seq`, and inserts the event. The lock order is always block, then sequence row. PostgreSQL `NOW()` is the only clock.

**The Redis guard** checks idempotency before cooldown, so a retried request replays its original reply. If Redis is unavailable, captures fail closed with `SERVER_BUSY`.

| Redis key | Purpose | TTL |
| --- | --- | --- |
| `idem:{uid}:<clientReqId>` | Cached reply for retries | 60s |
| `inflight:{uid}` | One capture at a time per user | 4s |
| `cd:{uid}` | Cooldown | 600ms |
| `presence:users` | Online count, multiple tabs counted once | 45s per entry |
| `rl:session:<ip>:<bucket>` | Session creation rate limit | 1 min |
| `board:deltas` (channel) | Cross-replica fan-out | n/a |

## Staying in sync

**Join without losing updates.** The server subscribes the new client before it reads the snapshot.

```mermaid
sequenceDiagram
  participant C as Client
  participant H as Hub
  participant P as PostgreSQL

  C->>H: connect /ws
  H->>H: register client and start buffering events
  H->>P: REPEATABLE READ snapshot
  P-->>H: seq, 1,000 blocks, active owners
  H-->>C: snapshot
  H-->>C: buffered events, skipping deltas with seq at or below the snapshot
  C->>H: auth (saved token, if any)
  H-->>C: auth_ok
```

**Two ordering tracks on the client:**

1. A tile updates immediately when `incoming.version > local.version`.
2. `contiguousSeq` advances only in order. A gap that lasts about 150ms triggers `GET /api/events?since=<seq>`.

**Recovery:**

| Situation | What happens |
| --- | --- |
| Sequence gap | Client fetches missed events |
| Redis subscription reconnects | Server sends `resync_check` with the current `seq` |
| Client more than 500 events behind, or history pruned | `410 Gone`, client reconnects for a fresh snapshot |
| Socket drops | Reconnect with jittered backoff (250ms to 5s). Pending clicks are dropped, never replayed |
| Slow consumer | Connection closed when its send buffer (256 frames) fills |
| Clock skew | Shield timers use a server clock offset |

## Data model

```mermaid
erDiagram
  users ||--o{ blocks : owns
  users ||--o{ board_events : captures
  blocks ||--o{ board_events : records

  users {
    uuid id PK
    text token_hash
    text display_name
    text color_hex
  }
  blocks {
    int id PK
    int x
    int y
    uuid owner_id FK
    bigint version
    timestamptz locked_until
  }
  board_events {
    bigint seq PK
    int block_id FK
    uuid prev_owner_id FK
    uuid new_owner_id FK
    bigint block_version
    timestamptz locked_until
  }
  board_meta {
    int id PK
    bigint current_seq
  }
```

Migrations are embedded in the binary and run at startup under a Postgres advisory lock, so replicas can boot together. `board_events` keeps the latest 10,000 rows, pruned every 10 minutes.

## API

### REST

| Method and path | Auth | Description |
| --- | --- | --- |
| `POST /api/session` | none | Create an anonymous user. Returns `user` and `token`. Rate limited per IP |
| `GET /api/me` | Bearer | Current user |
| `PATCH /api/me` | Bearer | Change display name (`{"displayName": "..."}`) |
| `GET /api/events?since=<seq>` | none | Events after `seq`, or `410` if a resync is required |
| `GET /healthz` | none | Liveness |
| `GET /readyz` | none | Readiness: Postgres, Redis, pub/sub |

### WebSocket (`/ws`)

JSON text frames with a `type` field.

| Direction | Types |
| --- | --- |
| Client to server | `auth`, `capture`, `ping` |
| Server to client | `snapshot`, `auth_ok`, `auth_error`, `delta`, `capture_ack`, `capture_rejected`, `presence`, `profile_updated`, `resync_check`, `pong`, `error` |

```json
{ "type": "capture", "clientReqId": "7f3c...", "blockId": 412, "expectedVersion": 3 }
```

Snapshot blocks are compact tuples: `[id, ownerIdx, version, lockedUntilMs]`, where `ownerIdx` indexes `users` and `-1` means unclaimed.

**Rejection reasons:** `UNAUTHENTICATED`, `INVALID_REQUEST`, `COOLDOWN`, `IN_FLIGHT`, `ALREADY_OWNED`, `LOCKED_BY_OTHER`, `STALE_VERSION`, `NOT_FOUND`, `CONFLICT`, `SERVER_BUSY`.

**Per-connection limits:** 10 messages/s (burst 20), 4 KiB per frame.

## Security

- Bearer tokens, no cookies and no tokens in query strings. The socket authenticates with its first `auth` frame.
- Only `SHA-256(token)` is stored.
- CORS and WebSocket upgrades require an exact `Origin` match. Wildcards are rejected at startup.
- Display names are stripped of Unicode control and bidi characters on the server and rendered as plain text.

## Run locally

Requirements: Docker, Go 1.26+, Node 20+. Run each block from the repository root.

Start Postgres and Redis. If port 5432 or 6379 is taken, set `POSTGRES_PORT` or `REDIS_PORT` on this command, then use the same ports in `DATABASE_URL` and `REDIS_URL` (in `.env`) and in the `TEST_*` URLs below:

```bash
docker compose up -d
```

Start the backend on `:8080`:

```bash
[ -f .env ] || cp .env.example .env; set -a && source .env && set +a && cd backend && go run ./cmd/server
```

Start the frontend on `:5173`, in a second terminal:

```bash
cd web && cp .env.example .env.local && npm install && npm run dev
```

To race against yourself, open a second player in a private window. A new tab in the same window reuses your saved session.

## Configuration

### Backend

| Variable | Default | Notes |
| --- | --- | --- |
| `DATABASE_URL` | required | Postgres connection string |
| `REDIS_URL` | required | Redis connection string |
| `ALLOWED_ORIGINS` | `http://localhost:5173` | Comma-separated exact origins |
| `PORT` | `8080` | |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `TRUST_PROXY` | `false` | Read the client IP from `X-Forwarded-For`. Enable only behind a proxy that sets it |
| `RATE_LIMIT_SESSION_PER_MIN` | `10` | New sessions per IP per minute |

### Frontend

| Variable | Default |
| --- | --- |
| `VITE_API_URL` | `http://localhost:8080` |
| `VITE_WS_URL` | `ws://localhost:8080/ws` |

## Testing and benchmarks

Backend tests. The Postgres and Redis integration tests **are skipped** unless both `TEST_*` variables are set:

```bash
cd backend && TEST_DATABASE_URL="postgres://turf:turf@localhost:5432/turf?sslmode=disable" TEST_REDIS_URL="redis://localhost:6379/0" go test -race -p 1 -count=1 ./...
```

Frontend tests (store ordering, viewport math, color contrast):

```bash
cd web && npm test
```

CI ([ci.yml](.github/workflows/ci.yml)) runs `go vet`, `go build` and the race tests against live Postgres and Redis, then `tsc --noEmit`, Vitest and `vite build`.

### Load generator

Start the backend with `RATE_LIMIT_SESSION_PER_MIN=200`, then:

```bash
cd backend && go run ./cmd/loadgen -bots 50 -duration 10s -mode mixed
```

Modes are `hotspot`, `spread` and `mixed`. Each run checks that all bots converge on the same board.

Measured locally (**50 bots, 10s, 700ms interval**):

| Mode | Sent | ACKs (ack/s) | Rejections | WS Errs | ACK RTT (p50 / p95 / max) | Remote Fan-Out (p50 / p95 / max) | Convergence |
| --- | ---: | ---: | --- | ---: | --- | --- | --- |
| `hotspot` (blocks `0..4`) | 651 | 10 (1.00) | 635 `LOCKED_BY_OTHER`, 6 `ALREADY_OWNED` | 0 | 2.71ms / 4.28ms / 6.04ms | n=460: 3.02ms / 6.41ms / 6.63ms | PASS (`seq=10`, `f1d027dd9080`) |
| `mixed` (70% hot, 30% spread) | 659 | 179 (17.90) | 475 `LOCKED_BY_OTHER`, 5 `ALREADY_OWNED` | 0 | 3.10ms / 5.71ms / 6.81ms | n=8522: 3.44ms / 6.08ms / 7.21ms | PASS (`seq=179`, `ea8ee5ef9527`) |

These are **localhost Docker loopback** numbers (macOS arm64), so cloud latency will be higher. In `hotspot`, 10 ACKs is the ceiling for 5 tiles with 5s shields over 10s. Fan-out sample counts are slightly below `acks × 49` because a remote delta can arrive before the sender records its own ack.

## Deploy

The frontend runs on Vercel and the backend on Render. The live URLs are at the top of this file.

**Backend (Render).** [render.yaml](render.yaml) is a blueprint that creates the API (from [Dockerfile](backend/Dockerfile)), PostgreSQL 16 and a Redis-compatible key-value store on free plans, with `/readyz` as the health check. It wires `DATABASE_URL` and `REDIS_URL` itself and sets `TRUST_PROXY=true`. `ALLOWED_ORIGINS` is the Vercel origin written in the file, so change it if you deploy your own copy. New commits deploy automatically.

**Backend (Railway, alternative).** Set the root directory to `backend/`. It uses [railway.toml](backend/railway.toml). Set `DATABASE_URL`, `REDIS_URL`, `ALLOWED_ORIGINS` (the exact Vercel origin) and `TRUST_PROXY=true`.

**Frontend (Vercel).** Set the root directory to `web/`. It uses [vercel.json](web/vercel.json) for the SPA rewrite and security headers. Set `VITE_API_URL` (`https://...`) and `VITE_WS_URL` (`wss://.../ws`).

## Design trade-offs

| Decision | Gain | Cost |
| --- | --- | --- |
| One `board_meta` sequence row | Strict total order with no extra infrastructure | All captures serialize on one row, which caps write throughput |
| Redis fails closed | Cooldown and idempotency hold across replicas | No captures during a Redis outage |
| Split deploy with bearer tokens | No serverless WebSocket timeouts, no third-party cookie blocking | Explicit CORS and first-frame auth |
| Bounded event log | Fixed storage | Clients far behind reload the whole board |
| Leaderboard computed in the browser | No `GROUP BY` load, always matches the rendered board | Recomputed on each update |

Out of scope on purpose: OAuth, chat, rooms and bots posing as players.
