CREATE TABLE sessions (
    id_hash        BYTEA PRIMARY KEY,
    login          TEXT NOT NULL,
    name           TEXT NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at     TIMESTAMPTZ NOT NULL,
    max_expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX sessions_expires_at ON sessions (expires_at);
CREATE INDEX sessions_login ON sessions (login);

CREATE TABLE login_failures (
    key        TEXT PRIMARY KEY,
    count      INT NOT NULL,
    window_end TIMESTAMPTZ NOT NULL
);
