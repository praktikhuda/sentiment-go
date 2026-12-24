CREATE TABLE IF NOT EXISTS news (
  id            BIGSERIAL PRIMARY KEY,
  url           TEXT UNIQUE NOT NULL,
  content_hash  TEXT UNIQUE NOT NULL,
  source        TEXT NOT NULL,
  title         TEXT NOT NULL,
  lead          TEXT NOT NULL DEFAULT '',
  published_at  TIMESTAMPTZ,
  fetched_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_news_pub ON news(published_at);

CREATE TABLE IF NOT EXISTS news_ticker (
  news_id BIGINT NOT NULL REFERENCES news(id) ON DELETE CASCADE,
  ticker  TEXT   NOT NULL,
  PRIMARY KEY (news_id, ticker)
);
CREATE INDEX IF NOT EXISTS idx_news_ticker_t ON news_ticker(ticker);

CREATE TABLE IF NOT EXISTS llm_output (
  id             BIGSERIAL PRIMARY KEY,
  news_id        BIGINT NOT NULL REFERENCES news(id) ON DELETE CASCADE,
  ticker         TEXT NOT NULL,
  model          TEXT NOT NULL,
  prompt_version TEXT NOT NULL,
  raw            TEXT NOT NULL,
  relevance      DOUBLE PRECISION,
  sentiment      DOUBLE PRECISION,
  confidence     DOUBLE PRECISION,
  catalyst_type  TEXT,
  time_horizon   TEXT,
  reasoning      TEXT,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (news_id, ticker, model, prompt_version)
);

CREATE TABLE IF NOT EXISTS signal (
  id              BIGSERIAL PRIMARY KEY,
  ticker          TEXT NOT NULL,
  ts              TIMESTAMPTZ NOT NULL DEFAULT now(),
  score           DOUBLE PRECISION,
  action          TEXT NOT NULL,
  tech            JSONB,
  price           DOUBLE PRECISION,
  config_version  TEXT,
  rejected_reason TEXT,
  feedback        TEXT,
  ret_1d DOUBLE PRECISION, ret_3d DOUBLE PRECISION, ret_5d DOUBLE PRECISION,
  ihsg_ret_1d DOUBLE PRECISION, ihsg_ret_3d DOUBLE PRECISION, ihsg_ret_5d DOUBLE PRECISION
);
CREATE INDEX IF NOT EXISTS idx_signal_ticker_ts ON signal(ticker, ts);

CREATE TABLE IF NOT EXISTS price_daily (
  ticker     TEXT NOT NULL,
  day        DATE NOT NULL,
  open       DOUBLE PRECISION NOT NULL,
  high       DOUBLE PRECISION NOT NULL,
  low        DOUBLE PRECISION NOT NULL,
  close      DOUBLE PRECISION NOT NULL,
  volume     BIGINT NOT NULL DEFAULT 0,
  fetched_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (ticker, day)
);

ALTER TABLE signal ADD COLUMN IF NOT EXISTS day        DATE;
ALTER TABLE signal ADD COLUMN IF NOT EXISTS model      TEXT;
ALTER TABLE signal ADD COLUMN IF NOT EXISTS mode       TEXT;
ALTER TABLE signal ADD COLUMN IF NOT EXISTS eff_weight DOUBLE PRECISION;
ALTER TABLE signal ADD COLUMN IF NOT EXISTS events     INT;
ALTER TABLE signal ADD COLUMN IF NOT EXISTS score_h4   DOUBLE PRECISION;
CREATE UNIQUE INDEX IF NOT EXISTS uq_signal_run ON signal(ticker, day, model, config_version) WHERE day IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_signal_day ON signal(day);

ALTER TABLE signal ADD COLUMN IF NOT EXISTS feedback_at TIMESTAMPTZ;
CREATE TABLE IF NOT EXISTS report_log (
  day     DATE PRIMARY KEY,
  sent_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
