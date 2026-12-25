CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT
);

CREATE TABLE IF NOT EXISTS files (
  id INTEGER PRIMARY KEY,
  path TEXT NOT NULL UNIQUE,
  session_id TEXT,
  kind TEXT,
  agent_id TEXT,
  size INTEGER,
  mtime INTEGER,
  "offset" INTEGER NOT NULL DEFAULT 0,
  sha256_prefix TEXT,
  first_seen TEXT,
  last_seen TEXT,
  deleted_at TEXT,
  next_retry_at TEXT NULL
);

CREATE TABLE IF NOT EXISTS records (
  id INTEGER PRIMARY KEY,
  file_id INTEGER NOT NULL REFERENCES files(id),
  line_no INTEGER NOT NULL,
  byte_off INTEGER NOT NULL,
  byte_len INTEGER NOT NULL,
  uuid TEXT,
  type TEXT,
  subtype TEXT,
  session_id TEXT,
  parent_uuid TEXT,
  ts TEXT,
  raw BLOB,
  superseded INTEGER DEFAULT 0,
  UNIQUE(file_id, line_no)
);
CREATE INDEX IF NOT EXISTS records_session_ts ON records(session_id, ts);
CREATE INDEX IF NOT EXISTS records_uuid ON records(uuid);

CREATE TABLE IF NOT EXISTS messages (
  record_id INTEGER PRIMARY KEY REFERENCES records(id),
  role TEXT,
  model TEXT,
  text TEXT,
  text_len INTEGER,
  has_thinking INTEGER,
  tool_names TEXT,
  cost_usd REAL,
  input_tokens INTEGER,
  output_tokens INTEGER,
  -- 1 or 0 once known; NULL on a row written before the columns existed or by
  -- an older binary, until the enrichment pass reads the archived line.
  is_compact_summary INTEGER,
  is_meta INTEGER
);

CREATE TABLE IF NOT EXISTS chunks (
  id INTEGER PRIMARY KEY,
  record_id INTEGER NOT NULL REFERENCES records(id),
  session_id TEXT,
  kind TEXT,
  role TEXT,
  ts TEXT,
  seq INTEGER,
  text TEXT NOT NULL,
  embedded_at TEXT NULL
);
CREATE INDEX IF NOT EXISTS chunks_record ON chunks(record_id);
CREATE INDEX IF NOT EXISTS chunks_session ON chunks(session_id);
CREATE INDEX IF NOT EXISTS chunks_pending ON chunks(id) WHERE embedded_at IS NULL;

-- chunk_vec is created by store.Migrate with the configured dimensions.

CREATE VIRTUAL TABLE IF NOT EXISTS chunk_fts USING fts5(
  text,
  content='chunks',
  content_rowid='id',
  tokenize='trigram'
);

CREATE VIRTUAL TABLE IF NOT EXISTS tool_fts USING fts5(
  text,
  record_id UNINDEXED,
  tokenize='trigram'
);

CREATE TABLE IF NOT EXISTS sessions (
  session_id TEXT PRIMARY KEY,
  project TEXT,
  cwd TEXT,
  git_branch TEXT,
  started TEXT,
  ended TEXT,
  title TEXT,
  custom_title TEXT,
  message_count INTEGER,
  kind TEXT
);

CREATE TABLE IF NOT EXISTS assets (
  id INTEGER PRIMARY KEY,
  profile TEXT,
  session_id TEXT,
  path TEXT NOT NULL UNIQUE,
  kind TEXT,
  size INTEGER,
  mtime INTEGER,
  mode INTEGER,
  sha256 TEXT,
  raw BLOB,
  first_seen TEXT,
  last_seen TEXT,
  deleted_at TEXT,
  failed_at TEXT,
  fail_reason TEXT,
  next_retry_at TEXT
);
CREATE INDEX IF NOT EXISTS assets_session ON assets(session_id);

CREATE VIRTUAL TABLE IF NOT EXISTS asset_fts USING fts5(
  text,
  asset_id UNINDEXED,
  tokenize='trigram'
);

CREATE TABLE IF NOT EXISTS file_changes (
  id INTEGER PRIMARY KEY,
  record_id INTEGER NOT NULL REFERENCES records(id),
  tool_use_id TEXT,
  result_record_id INTEGER NULL REFERENCES records(id),
  result_ok INTEGER NULL,
  session_id TEXT,
  profile TEXT,
  ts TEXT,
  tool TEXT,
  file_path TEXT NOT NULL,
  op TEXT,
  added_chars INTEGER,
  removed_chars INTEGER,
  excerpt TEXT
);
CREATE INDEX IF NOT EXISTS file_changes_record ON file_changes(record_id);
CREATE INDEX IF NOT EXISTS file_changes_session ON file_changes(session_id);
CREATE INDEX IF NOT EXISTS file_changes_tool_use ON file_changes(tool_use_id);

CREATE VIRTUAL TABLE IF NOT EXISTS file_fts USING fts5(
  file_path,
  change_id UNINDEXED,
  tokenize='trigram'
);

CREATE TABLE IF NOT EXISTS tool_outputs (
  record_id INTEGER NOT NULL REFERENCES records(id),
  idx INTEGER NOT NULL,
  tool_use_id TEXT,
  inline_bytes INTEGER,
  saved_path TEXT,
  asset_id INTEGER NULL REFERENCES assets(id),
  UNIQUE(record_id, idx)
);
CREATE INDEX IF NOT EXISTS tool_outputs_unresolved ON tool_outputs(saved_path) WHERE saved_path IS NOT NULL AND asset_id IS NULL;

CREATE TABLE IF NOT EXISTS summaries (
  id INTEGER PRIMARY KEY,
  record_id INTEGER NULL REFERENCES records(id),
  idx INTEGER NULL,
  asset_id INTEGER NULL REFERENCES assets(id),
  change_id INTEGER NULL REFERENCES file_changes(id),
  text TEXT,
  model TEXT,                          -- <provider>:<model> that wrote or failed the row; NULL when skipped
  created_at TEXT,
  status TEXT NOT NULL DEFAULT 'ok',   -- ok | skipped | failed
  fail_reason TEXT,                    -- why it was skipped or failed
  UNIQUE(record_id, idx),
  UNIQUE(asset_id)
);

INSERT OR IGNORE INTO meta(key, value) VALUES ('schema_version', '1');

-- One row per migration this archive has had (see migrations.go).
CREATE TABLE IF NOT EXISTS migrations (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  breaking INTEGER NOT NULL DEFAULT 0,
  applied_at TEXT NOT NULL,
  app TEXT
);

-- One row per part of one API response (see internal/usage). Derived from
-- records.raw; "session-index usage backfill" rebuilds it.
CREATE TABLE IF NOT EXISTS usage (
  message_id TEXT NOT NULL,
  part TEXT NOT NULL,
  record_id INTEGER NOT NULL,
  file_id INTEGER NOT NULL,
  session_id TEXT NOT NULL,
  forked INTEGER NOT NULL DEFAULT 0,
  ts TEXT,
  model TEXT,
  agent_type TEXT,
  skill TEXT,
  effort TEXT,
  speed TEXT,
  geo TEXT,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_5m_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0,
  thinking_tokens INTEGER NOT NULL DEFAULT 0,
  web_search INTEGER NOT NULL DEFAULT 0,
  web_fetch INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (message_id, part)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS usage_ts ON usage(ts);
CREATE INDEX IF NOT EXISTS usage_session ON usage(session_id);

-- FTS rows holding a NUL byte whose delete waits for the next FTS rebuild
-- (see internal/store/fts_nul.go). digest identifies the row's content; rid
-- is the FTS rowid (the chunk id for chunk_fts, with an empty digest).
CREATE TABLE IF NOT EXISTS fts_pending (
  tbl TEXT NOT NULL,
  rid INTEGER NOT NULL,
  digest TEXT NOT NULL,
  PRIMARY KEY(tbl, rid)
) WITHOUT ROWID;
