CREATE TABLE IF NOT EXISTS tasks (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    thread_id      INTEGER NOT NULL,
    title          TEXT NOT NULL DEFAULT '',
    description    TEXT NOT NULL DEFAULT '',
    phase          TEXT NOT NULL,
    failed_from    TEXT NOT NULL DEFAULT '',
    session_id     TEXT NOT NULL DEFAULT '',
    affected_repos TEXT NOT NULL DEFAULT 'null',
    branch         TEXT NOT NULL DEFAULT '',
    pr_urls        TEXT NOT NULL DEFAULT 'null',
    fix_attempts   INTEGER NOT NULL DEFAULT 0,
    addendum_n     INTEGER NOT NULL DEFAULT 0,
    pending_repos  TEXT NOT NULL DEFAULT 'null',
    run_in_flight  INTEGER NOT NULL DEFAULT 0,
    run_pid        INTEGER NOT NULL DEFAULT 0,
    last_run       TEXT NOT NULL DEFAULT 'null',
    pending        TEXT NOT NULL DEFAULT 'null',
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS tasks_thread ON tasks(thread_id);
CREATE TABLE IF NOT EXISTS releases (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    thread_id  INTEGER NOT NULL,
    task_id    INTEGER NOT NULL DEFAULT 0,
    status     TEXT NOT NULL,
    version    TEXT NOT NULL DEFAULT '',
    branch     TEXT NOT NULL DEFAULT '',
    pr_url     TEXT NOT NULL DEFAULT '',
    tag        TEXT NOT NULL DEFAULT '',
    runs       TEXT NOT NULL DEFAULT '{}',
    tagged_at  INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id    INTEGER NOT NULL,
    role       TEXT NOT NULL,
    text       TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
