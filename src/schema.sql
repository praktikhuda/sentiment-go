CREATE TABLE IF NOT EXISTS news(
  id INTEGER PRIMARY KEY, url TEXT UNIQUE, content_hash TEXT UNIQUE,
  source TEXT, title TEXT, lead TEXT,
  published_at TEXT, fetched_at TEXT);
CREATE TABLE IF NOT EXISTS news_ticker(
  news_id INTEGER, ticker TEXT, PRIMARY KEY(news_id,ticker));
CREATE TABLE IF NOT EXISTS llm_output(
  id INTEGER PRIMARY KEY, news_id INTEGER, ticker TEXT, model TEXT, prompt_version TEXT,
  raw TEXT, relevance REAL, sentiment REAL, confidence REAL,
  catalyst_type TEXT, time_horizon TEXT, reasoning TEXT, created_at TEXT,
  UNIQUE(news_id,ticker,model,prompt_version));
CREATE TABLE IF NOT EXISTS signal(
  id INTEGER PRIMARY KEY, ticker TEXT, ts TEXT, score REAL, action TEXT,
  tech_json TEXT, price REAL, config_version TEXT, rejected_reason TEXT,
  feedback TEXT, ret_1d REAL, ret_3d REAL, ret_5d REAL, ihsg_ret_1d REAL, ihsg_ret_3d REAL, ihsg_ret_5d REAL);
CREATE INDEX IF NOT EXISTS idx_news_pub ON news(published_at);
