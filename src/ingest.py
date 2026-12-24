#!/usr/bin/env python3
"""Agent 1 (deterministik): RSS -> dedup -> ticker match -> SQLite. Stdlib only."""
import hashlib, html, json, re, sqlite3, sys, urllib.request
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime
from pathlib import Path
import xml.etree.ElementTree as ET

ROOT = Path(__file__).resolve().parent.parent
DB = ROOT / "data" / "engine.db"
FEEDS = {  # source: (url, bobot kredibilitas w_i)
    "cnbc_market": ("https://www.cnbcindonesia.com/market/rss", 0.7),
    "cnbc_all": ("https://www.cnbcindonesia.com/rss", 0.7),
    "kontan_investasi": ("https://investasi.kontan.co.id/rss", 0.7),
    "idxchannel": ("https://www.idxchannel.com/rss", 0.7),
    "detik_finance": ("https://finance.detik.com/moneter/rss", 0.7),
    "cnn_ekonomi": ("https://www.cnnindonesia.com/ekonomi/rss", 0.7),
    "antara_ekonomi": ("https://www.antaranews.com/rss/ekonomi-bisnis.xml", 0.4),
}
TICKERS = json.loads((Path(__file__).parent / "tickers.json").read_text())
UA = {"User-Agent": "Mozilla/5.0"}

def db():
    c = sqlite3.connect(DB); c.execute("PRAGMA journal_mode=WAL")
    c.executescript((Path(__file__).parent / "schema.sql").read_text()); return c

def clean(s): return re.sub(r"\s+", " ", re.sub(r"<[^>]+>", " ", html.unescape(s or ""))).strip()

def match(text):
    t = " " + text.lower() + " "
    out = []
    for tk, aliases in TICKERS.items():
        code_hit = re.search(r"(?<![A-Za-z0-9])" + tk + r"(?![A-Za-z0-9])", text)
        name_hit = any(re.search(r"(?<![a-z0-9])" + re.escape(a) + r"(?![a-z0-9])", t) for a in aliases[1:])
        if code_hit or name_hit: out.append(tk)
    return out

def sanitize(raw):
    t = raw.decode("utf-8", "ignore")
    t = re.sub(r"[\x00-\x08\x0b\x0c\x0e-\x1f]", "", t)
    return re.sub(r"&(?!(?:amp|lt|gt|quot|apos|#\d+|#x[0-9a-fA-F]+);)", "&amp;", t).encode()

def fetch(url):
    return urllib.request.urlopen(urllib.request.Request(url, headers=UA), timeout=20).read()

def main():
    c = db(); now = datetime.now(timezone.utc).isoformat(timespec="seconds")
    stats = {"seen": 0, "new": 0, "matched": 0}
    for src, (url, _w) in FEEDS.items():
        try: root = ET.fromstring(sanitize(fetch(url)))
        except Exception as e: print(f"[warn] {src}: {e}", file=sys.stderr); continue
        for it in root.iter("item"):
            stats["seen"] += 1
            title = clean(it.findtext("title")); link = (it.findtext("link") or "").strip()
            lead = clean(it.findtext("description"))[:800]
            try: pub = parsedate_to_datetime(it.findtext("pubDate")).astimezone(timezone.utc).isoformat(timespec="seconds")
            except Exception: pub = None
            h = hashlib.sha1(re.sub(r"\W+", "", title.lower()).encode()).hexdigest()
            tks = match(title + " " + lead)
            if not tks: continue  # filter: hanya berita yang menyebut emiten target
            try:
                cur = c.execute("INSERT INTO news(url,content_hash,source,title,lead,published_at,fetched_at) VALUES(?,?,?,?,?,?,?)",
                                (link, h, src, title, lead, pub, now))
            except sqlite3.IntegrityError: continue
            stats["new"] += 1; stats["matched"] += len(tks)
            c.executemany("INSERT OR IGNORE INTO news_ticker VALUES(?,?)", [(cur.lastrowid, t) for t in tks])
    c.commit(); print(json.dumps(stats))
if __name__ == "__main__": main()
