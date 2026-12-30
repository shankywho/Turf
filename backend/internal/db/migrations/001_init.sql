CREATE TABLE IF NOT EXISTS users (
    id UUID PRIMARY KEY,
    token_hash TEXT UNIQUE NOT NULL,
    display_name TEXT NOT NULL,
    color_hex TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS blocks (
    id INT PRIMARY KEY CHECK (id >= 0 AND id < 1000),
    x INT NOT NULL CHECK (x >= 0 AND x < 40),
    y INT NOT NULL CHECK (y >= 0 AND y < 25),
    owner_id UUID NULL REFERENCES users(id),
    version BIGINT NOT NULL DEFAULT 0,
    captured_at TIMESTAMPTZ NULL,
    locked_until TIMESTAMPTZ NULL,
    UNIQUE (x, y)
);

CREATE INDEX IF NOT EXISTS idx_blocks_owner ON blocks(owner_id) WHERE owner_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS board_meta (
    id INT PRIMARY KEY CHECK (id = 1),
    current_seq BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS board_events (
    seq BIGINT PRIMARY KEY,
    block_id INT NOT NULL REFERENCES blocks(id),
    prev_owner_id UUID NULL REFERENCES users(id),
    new_owner_id UUID NOT NULL REFERENCES users(id),
    block_version BIGINT NOT NULL,
    locked_until TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_board_events_created_at ON board_events(created_at);

INSERT INTO board_meta (id, current_seq) VALUES (1, 0) ON CONFLICT (id) DO NOTHING;

INSERT INTO blocks (id, x, y)
SELECT i, i % 40, i / 40
FROM generate_series(0, 999) AS i
ON CONFLICT (id) DO NOTHING;
