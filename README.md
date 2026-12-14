# feedsystem

[简体中文](README.zh-CN.md) · **English**

A short-video feed system built with Go, Gin, Redis, and MySQL. The core loop follows [LeoninCS/feedsystem_video_go](https://github.com/LeoninCS/feedsystem_video_go): user registration and login, video publishing, feed browsing, likes, comments, follows, and a hot ranking.

## Contents

- [Features](#features)
- [Tech Stack](#tech-stack)
- [Quick Start with Docker Compose](#quick-start-with-docker-compose)
- [Local Development](#local-development)
- [Environment Variables](#environment-variables)
- [API Reference](#api-reference)
- [Load Testing](#load-testing)
- [Project Layout](#project-layout)
- [Roadmap](#roadmap)

## Features

| Module | Capability |
|--------|------------|
| User | Register, login, JWT issuing and verification, lookup by ID |
| Video | Publish videos, feed listing (cursor pagination with a hot window cache), video detail |
| Upload | Single-file upload (≤100MB); chunked upload (≤1GB) with resume, SHA-256 chunk digest verification, and idempotent merge; 2GB per-user quota; pluggable local disk or S3-compatible object storage |
| Like | Like and unlike (deduplicated by a composite unique index), record and counter updated in one transaction, liked status, list of liked videos, heat accumulation |
| Comment | Post comments (counted toward heat), comment listing |
| Follow | Follow, unfollow, follow status, following feed (push-pull hybrid: regular authors push to follower timelines, large accounts are aggregated at read time) |
| Hot ranking | Likes and comments aggregated into minute buckets over the last hour, snapshot cached for 30 seconds, offset/limit pagination |
| Likes ranking | Ordered by like count with a composite cursor, backed by a `(likes_count, id)` index |
| Middleware | Request logging, JWT auth (required and optional), token-bucket rate limiting (Redis + Lua, applied to register, login, publish, and upload endpoints) |
| Reliability | Retry queue and dead-letter queue for failed fan-out, background sweep for pending fan-out records, graceful shutdown (in-flight requests, background loops, and connections) for both processes |

## Tech Stack

| Layer | Technology |
|-------|------------|
| Language | Go 1.26 |
| Web framework | Gin |
| Database | MySQL with GORM |
| Cache | Redis (go-redis) |
| Message queue | RabbitMQ (amqp091-go), used for asynchronous fan-out |
| Auth | JWT (golang-jwt) with bcrypt |
| Object storage | minio-go (optional, S3-compatible) |
| Deployment | Docker Compose (MySQL, Redis, RabbitMQ, API, Worker) |

## Quick Start with Docker Compose

```bash
docker compose up -d --build
```

This starts five containers: MySQL, Redis, RabbitMQ, API, and Worker. The API listens on `http://localhost:8080`, and the RabbitMQ management console is at `http://localhost:15672` (`feed` / `feed123`).

A sixth service (MinIO) sits behind an optional profile. Start it together with the stack and point the API at it to store uploads in object storage instead of local disk:

```bash
docker compose --profile minio up -d --build
# To route the api container to MinIO, inject into the api service environment:
#   FEED_S3_ENDPOINT=http://minio:9000
#   FEED_S3_ACCESS_KEY=feed
#   FEED_S3_SECRET_KEY=feed123456
#   FEED_S3_PUBLIC_URL=http://127.0.0.1:9000
```

## Local Development

```bash
# 1. Create database and user (safe to re-run; defaults live in bootstrap)
mysql -u root < mysql-setup-feed.sql

# 2. Start Redis and RabbitMQ
service redis-server start
service rabbitmq-server start

# 3. Start the two processes
go run ./cmd/api
go run ./cmd/worker

# 4. Demo page at http://localhost:8080/
#    Register, log in, upload and publish, like videos, switch between the four lists, page latest/following with cursors
```

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `FEED_HTTP_ADDR` | `:8080` | Listen address |
| `FEED_DB_USER` / `FEED_DB_PASSWORD` / `FEED_DB_ADDR` / `FEED_DB_NAME` | local defaults | MySQL connection |
| `FEED_DB_READ_ADDR` | empty | Replica address; when set, read queries route to the replica (detail reads route to primary within 2s after a user's write), otherwise everything stays on the primary |
| `FEED_REDIS_ADDR` | `localhost:6379` | Redis address |
| `FEED_JWT_SECRET` | dev-only built-in key | JWT signing secret; must be injected in production |
| `FEED_OBJECT_KEY_SECRET` | dev-only built-in key | HMAC secret used to derive merged upload object keys; must be injected in production |
| `FEED_MQ_ADDR` | `amqp://guest:guest@127.0.0.1:5672/` | RabbitMQ address |
| `FEED_MQ_DISABLED` | unset | Set to `1` to fall back to synchronous fan-out |
| `FEED_FANOUT_THRESHOLD` | `1000` | Authors above this follower count are aggregated at read time |
| `FEED_CACHE_DISABLED` | unset | Set to `1` to disable the feed cache |
| `FEED_ACCESS_LOG` | unset | Set to `0` to disable access logging |
| `FEED_UPLOAD_DIR` | `uploads` | Local storage directory when object storage is not configured |
| `FEED_S3_ENDPOINT` | empty | S3-compatible endpoint such as `http://127.0.0.1:9000`; setting it switches to object storage |
| `FEED_S3_ACCESS_KEY` | empty | Object storage access key |
| `FEED_S3_SECRET_KEY` | empty | Object storage secret key |
| `FEED_S3_BUCKET` | `feed` | Bucket name, created automatically with a public read policy |
| `FEED_S3_PUBLIC_URL` | same as endpoint | Public URL prefix when serving through a CDN or reverse proxy |

## API Reference

### User

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| POST | `/register` | No | Register (alphanumeric username, password hashed with bcrypt) |
| POST | `/login` | No | Log in, returns a JWT |
| GET | `/user?id=1` | No | Look up a user by ID |

### Video

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| POST | `/video/upload` | JWT | Single-file upload (≤100MB, mp4/webm/mov, file header checked), returns `/media/...` on local disk or full public URL on S3 |
| POST | `/video/upload/chunk` | JWT | Upload one chunk (client slices 5MB, server cap 6MB, total ≤1GB) with `upload_id`, `index`, `total`, `file`, and optional `digest` (SHA-256) |
| GET | `/video/upload/status?upload_id=` | JWT | List received chunk indexes, used for resume |
| POST | `/video/upload/complete` | JWT | Stream-merge chunks; idempotent by merged object existence; returns 400 when chunks are missing |
| POST | `/video/publish` | JWT | Publish a video (title ≤100 chars, play URL ≤500 bytes); supports `Idempotency-Key` |
| GET | `/videos?limit=&cursor=` | Optional | Feed listing (cursor pagination over a 500-id Redis window, returns `next_cursor`; includes `is_liked` when a JWT is present) |
| GET | `/video/detail?id=` | Optional | Video detail (backed by video object cache; includes `is_liked` when a JWT is present) |

### Like

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| POST | `/video/like` | JWT | Like (400 on duplicate); record and counter share one transaction; heat updated synchronously |
| POST | `/video/unlike` | JWT | Unlike (400 when not liked); counter never drops below zero; decrements current minute bucket heat (hot ranking filters to positive scores) |
| GET | `/video/isLiked?video_id=` | JWT | Whether the current user liked the video |
| GET | `/video/liked?limit=&cursor=` | JWT | Videos liked by the current user (cursor is the like record ID) |

### Comment

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| POST | `/comment/publish` | JWT | Post a comment (≤500 chars, video must exist) |
| GET | `/comment/list?video_id=&limit=&cursor=` | No | Comments of a video (cursor pagination, cursor is the comment ID) |

### Follow

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| POST | `/social/follow` | JWT | Follow (400 on duplicate) |
| POST | `/social/unfollow` | JWT | Unfollow (400 when not following) |
| GET | `/social/isFollowing?vlogger_id=` | JWT | Whether the current user follows the target |
| GET | `/feed/following?limit=&cursor=` | JWT | Following feed (latest videos from followed authors, cursor pagination) |

### Feed and rankings

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| GET | `/feed/hot?limit=&offset=` | No | Hot ranking over the last hour, aggregated from minute buckets, offset capped at 100 |
| GET | `/feed/likes-rank?limit=&cursor=` | No | Likes ranking with a composite cursor such as `20_111653` |

### Operations

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| GET | `/auth-test` | JWT | Exercises the auth middleware |
| GET | `/healthz` | No | Health check (503 when MySQL is unavailable, degraded status when Redis is unavailable) |

## Load Testing

Local mixed-workload testing with [k6](https://k6.io/): 50 virtual users, 5000 iterations, 50% feed listing, 20% video detail, 30% comment posting. The environment, workload model, and limitations are documented in [docs/performance-testing.md](docs/performance-testing.md).

| Configuration | RPS | P95 latency | Error rate |
|---------------|-----|-------------|------------|
| No cache (MySQL only) | ~7400 | ~16.2 ms | 0% |
| **Two-level cache (timeline + video objects)** | **~7900** | **~16.2 ms** | 0% |

> Median of three runs. The cache adds roughly 6% throughput: the cached query is a primary-key range scan costing about 0.2 ms, while request time is dominated by serialization and networking. The aggregate P95 is set by the comment write path (about 19 ms), which the read cache does not touch.

```bash
# Run the load test
k6 run loadtest.js

# Comparison run with the cache disabled
FEED_CACHE_DISABLED=1 go run ./cmd/api
k6 run loadtest.js
```

## Project Layout

```
feed/
├── cmd/
│   ├── api/main.go             # API process: dependencies, migrations, routes, fan-out publishing, GC loops
│   └── worker/main.go          # Worker process: consumes fan-out messages, sweeps pending records, reconnects on failure
├── bootstrap/                  # Shared initialization: primary/replica DB pools, Redis client
├── models/                     # Entities mapped to tables
│   └── user.go / video.go / like.go / follow.go / comment.go
├── repos/                      # Data access layer: all MySQL operations (primary/replica routing)
│   └── db.go / user_repo.go / video_repo.go / like_repo.go / follow_repo.go / comment_repo.go / upload_repo.go
├── services/                   # Business layer: orchestration, Redis caching, fan-out, storage, unit tests
│   ├── redis.go / user_service.go / video_service.go / follow_service.go / comment_service.go
│   ├── ratelimit.go            # Token-bucket rate limiting with an atomic Lua script (Redis Hash)
│   ├── hot_rank.go             # Sliding-window hot ranking: minute buckets, snapshot, pagination
│   ├── timeline.go             # Follow timelines: write fan-out, backfill, unfollow cleanup, pending sweeper
│   ├── read_routing.go         # Short-lived primary-read marker after user writes
│   ├── upload.go               # Chunked upload: resume, digest verification, HMAC key derivation, stream merge
│   ├── upload_quota.go         # Per-user cumulative upload quota (Redis + Lua)
│   ├── upload_gc.go            # Expired chunk object cleanup
│   ├── upload_orphan_gc.go     # Local unreferenced upload file cleanup
│   ├── storage.go              # Storage abstraction: local disk or S3-compatible object storage
│   ├── lock.go                 # Distributed lock for cache rebuild and upload merge (SET NX PX + Lua release)
│   ├── jwt.go                  # JWT secret loading
│   ├── rank_service.go         # Likes ranking with composite cursor
│   ├── mq.go                   # Fan-out publishing, consumption, retry, and dead-letter
│   └── *_test.go               # Unit tests (window slice, merge, cursor, retry plan, fake S3, GC)
├── handlers/                   # HTTP layer: parse, call services, return JSON, middleware
│   ├── user.go / video.go / follow.go / comment.go / helper.go
│   ├── auth.go                 # Required and optional JWT middleware
│   ├── ratelimit.go            # Rate-limiting middleware and per-endpoint quotas
│   ├── health.go               # /healthz check (MySQL + Redis status)
│   ├── logger.go               # Access logging
│   └── limit_test.go           # Pagination limit clamping tests
├── docs/
│   └── performance-testing.md  # k6 load-test methodology, results, and caveats
├── loadtest.js                 # k6 mixed-workload load test script
├── mysql-setup-feed.sql        # Local MySQL database and user initialization script
├── preview.html                # Demo page: login, upload and publish, likes, four lists, latest/following cursor paging
├── uploads/                    # Local uploaded videos and chunks (gitignored), served under /media
├── Dockerfile                  # Multi-stage build producing the api and worker binaries
└── docker-compose.yml          # Five default services plus an optional MinIO profile
```

## Roadmap

- [x] Cache breakdown and avalanche protection (singleflight, distributed lock, TTL jitter)
- [x] Asynchronous fan-out over RabbitMQ
- [x] Retry queue, dead-letter queue, and sweep for pending fan-out
- [x] Graceful shutdown for the API and worker processes
- [ ] Cache penetration protection for non-existent video IDs (null caching or Bloom filter)
- [ ] Monitoring dashboards, replica lag monitoring, and a replay tool for dead-letter messages
