#!/usr/bin/env python3
"""
Link Hub 轻量双 FTS5 中英文跨窗索引与秒搜工具（link-fts）

基于系统内置 Python3 + SQLite FTS5（零 CGO、额外常驻内存 <10 MiB）：
1. messages_fts（unicode61）：主全文表，索引全部会话消息、记忆/工作日志及截断前 8KB 的工具输出；
2. messages_fts_trigram（trigram）：中文与任意子串索引表，显式跳过 hidden 会话与 tool 输出防膨胀。

常用示例：
  link-fts sync --json
  link-fts sync --session-file /opt/remote-agent-hub/chats/mac/meshpilot/agy_xxx.json
  link-fts search --query "声纹门控" --assistant link-dev --limit 10 --json
  link-fts stats --json
"""

import argparse
import datetime
import json
import os
import re
import sqlite3
import sys
import time
from pathlib import Path
from zoneinfo import ZoneInfo

TZ = ZoneInfo("Asia/Shanghai")

DEFAULT_DB_PATH = "/opt/remote-agent-hub/data/search_index.sqlite3"
DEFAULT_CHATS_DIR = "/opt/remote-agent-hub/chats"
DEFAULT_ASSISTANTS_DIR = "/opt/remote-agent-hub/workspace/assistants"
DEFAULT_ASSISTANTS_STORE = "/opt/remote-agent-hub/hub-assistants.json"

MAX_TOOL_OUTPUT_BYTES = 8 * 1024
MAX_TOOL_INPUT_BYTES = 1024
WORKLOG_TS_RE = re.compile(r"^-\s+\*\*(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2})\*\*")


def slice_utf8_bytes(text: str, max_bytes: int) -> str:
    """按 UTF-8 字节上限安全截断字符串，不劈断多字节字符。"""
    if not text or max_bytes <= 0:
        return ""
    raw = text.encode("utf-8")
    if len(raw) <= max_bytes:
        return text
    cut = raw[:max_bytes]
    while cut:
        try:
            return cut.decode("utf-8")
        except UnicodeDecodeError:
            cut = cut[:-1]
    return ""


def open_db(db_path: str, create: bool = True) -> sqlite3.Connection:
    p = Path(db_path)
    if not create and not p.is_file():
        raise FileNotFoundError(f"索引数据库不存在: {db_path}")
    if create:
        p.parent.mkdir(parents=True, exist_ok=True)
    existed = p.is_file()
    conn = sqlite3.connect(str(p), timeout=5.0)
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA journal_mode=WAL")
    conn.execute("PRAGMA synchronous=NORMAL")
    conn.execute("PRAGMA temp_store=MEMORY")
    conn.execute("PRAGMA cache_size=-2000")
    conn.execute("PRAGMA busy_timeout=5000")
    if create:
        init_schema(conn)
        if not existed:
            try:
                os.chmod(str(p), 0o600)
            except OSError:
                pass
    return conn


def init_schema(conn: sqlite3.Connection) -> None:
    conn.executescript(
        """
        CREATE TABLE IF NOT EXISTS indexed_files (
            file_path TEXT PRIMARY KEY,
            source_type TEXT NOT NULL,
            session_id TEXT NOT NULL DEFAULT '',
            assistant_id TEXT NOT NULL DEFAULT '',
            assistant_slug TEXT NOT NULL DEFAULT '',
            session_title TEXT NOT NULL DEFAULT '',
            archived INTEGER NOT NULL DEFAULT 0,
            hidden INTEGER NOT NULL DEFAULT 0,
            mtime_ns INTEGER NOT NULL,
            size INTEGER NOT NULL,
            updated_at INTEGER NOT NULL
        );

        CREATE TABLE IF NOT EXISTS docs (
            doc_id INTEGER PRIMARY KEY AUTOINCREMENT,
            file_path TEXT NOT NULL,
            source_type TEXT NOT NULL,
            session_id TEXT NOT NULL DEFAULT '',
            assistant_id TEXT NOT NULL DEFAULT '',
            assistant_slug TEXT NOT NULL DEFAULT '',
            session_title TEXT NOT NULL DEFAULT '',
            archived INTEGER NOT NULL DEFAULT 0,
            hidden INTEGER NOT NULL DEFAULT 0,
            message_id TEXT NOT NULL DEFAULT '',
            role TEXT NOT NULL DEFAULT '',
            timestamp INTEGER NOT NULL DEFAULT 0,
            in_trigram INTEGER NOT NULL DEFAULT 0,
            content TEXT NOT NULL
        );

        CREATE INDEX IF NOT EXISTS idx_docs_file_path ON docs(file_path);
        CREATE INDEX IF NOT EXISTS idx_docs_assistant_id ON docs(assistant_id);
        CREATE INDEX IF NOT EXISTS idx_docs_assistant_slug ON docs(assistant_slug);
        CREATE INDEX IF NOT EXISTS idx_docs_session_id ON docs(session_id);
        CREATE INDEX IF NOT EXISTS idx_docs_source_type ON docs(source_type);

        CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
            content,
            session_title,
            content='docs',
            content_rowid='doc_id',
            tokenize='unicode61 remove_diacritics 2'
        );

        CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts_trigram USING fts5(
            content,
            session_title,
            content='docs',
            content_rowid='doc_id',
            tokenize='trigram'
        );
        """
    )


def load_assistant_maps(store_path: str) -> tuple[dict[str, str], dict[str, str], dict[str, tuple[str, str]]]:
    """读取助理注册表，建立 id->slug、slug->id 以及 sessionId/historyIds->(id, slug) 映射。"""
    id_to_slug: dict[str, str] = {}
    slug_to_id: dict[str, str] = {}
    session_to_ast: dict[str, tuple[str, str]] = {}
    if not store_path or not os.path.isfile(store_path):
        return id_to_slug, slug_to_id, session_to_ast
    try:
        with open(store_path, "r", encoding="utf-8") as fh:
            raw = json.load(fh)
    except Exception:
        return id_to_slug, slug_to_id, session_to_ast

    items = raw.get("items") if isinstance(raw, dict) else raw
    if not isinstance(items, list):
        return id_to_slug, slug_to_id, session_to_ast

    for it in items:
        if not isinstance(it, dict):
            continue
        aid = str(it.get("id") or "").strip()
        slug = str(it.get("slug") or "").strip()
        if not aid:
            continue
        id_to_slug[aid] = slug
        if slug:
            slug_to_id[slug.lower()] = aid
        sid = str(it.get("sessionId") or "").strip()
        if sid:
            session_to_ast[sid] = (aid, slug)
        for hid in it.get("historyIds") or []:
            hs = str(hid or "").strip()
            if hs:
                session_to_ast[hs] = (aid, slug)
    return id_to_slug, slug_to_id, session_to_ast


def delete_file_docs(conn: sqlite3.Connection, file_path: str) -> int:
    """删除某个文件对应的全部 docs 及双 FTS5 索引条目。"""
    rows = conn.execute(
        "SELECT doc_id, content, session_title, in_trigram FROM docs WHERE file_path = ?",
        (file_path,),
    ).fetchall()
    for r in rows:
        doc_id = r["doc_id"]
        content = r["content"]
        title = r["session_title"]
        conn.execute(
            "INSERT INTO messages_fts(messages_fts, rowid, content, session_title) VALUES('delete', ?, ?, ?)",
            (doc_id, content, title),
        )
        if r["in_trigram"]:
            conn.execute(
                "INSERT INTO messages_fts_trigram(messages_fts_trigram, rowid, content, session_title) VALUES('delete', ?, ?, ?)",
                (doc_id, content, title),
            )
    conn.execute("DELETE FROM docs WHERE file_path = ?", (file_path,))
    conn.execute("DELETE FROM indexed_files WHERE file_path = ?", (file_path,))
    return len(rows)


def insert_doc_row(
    conn: sqlite3.Connection,
    *,
    file_path: str,
    source_type: str,
    session_id: str,
    assistant_id: str,
    assistant_slug: str,
    session_title: str,
    archived: int,
    hidden: int,
    message_id: str,
    role: str,
    timestamp: int,
    content: str,
) -> None:
    # 中文子串表显式跳过 hidden 会话与 tool 输出，防止索引体积膨胀
    in_trigram = 1 if (hidden == 0 and role != "tool") else 0
    cur = conn.execute(
        """
        INSERT INTO docs (
            file_path, source_type, session_id, assistant_id, assistant_slug,
            session_title, archived, hidden, message_id, role, timestamp, in_trigram, content
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        """,
        (
            file_path,
            source_type,
            session_id,
            assistant_id,
            assistant_slug,
            session_title,
            archived,
            hidden,
            message_id,
            role,
            timestamp,
            in_trigram,
            content,
        ),
    )
    doc_id = cur.lastrowid
    conn.execute(
        "INSERT INTO messages_fts(rowid, content, session_title) VALUES (?, ?, ?)",
        (doc_id, content, session_title),
    )
    if in_trigram:
        conn.execute(
            "INSERT INTO messages_fts_trigram(rowid, content, session_title) VALUES (?, ?, ?)",
            (doc_id, content, session_title),
        )


def extract_session_message_docs(msg: dict) -> list[tuple[str, str]]:
    """从单条会话消息中提取 (role, content) 列表：主文本 + 截断至 8KB 的工具输出。"""
    role = str(msg.get("role") or "").strip().lower()
    if role not in ("user", "assistant"):
        return []
    out: list[tuple[str, str]] = []
    text_chunks: list[str] = []
    direct_text = str(msg.get("text") or "").strip()
    if direct_text:
        text_chunks.append(direct_text)

    parts = msg.get("parts") or []
    if isinstance(parts, list):
        for p in parts:
            if not isinstance(p, dict):
                continue
            ptype = str(p.get("type") or "").strip().lower()
            if ptype == "text":
                t = str(p.get("text") or "").strip()
                if t:
                    text_chunks.append(t)
            elif ptype == "tool":
                tool_name = str(p.get("toolName") or p.get("tool") or "").strip()
                tool_out = str(p.get("output") or "").strip()
                tool_in = p.get("input")
                in_str = ""
                if isinstance(tool_in, str):
                    in_str = slice_utf8_bytes(tool_in.strip(), MAX_TOOL_INPUT_BYTES)
                elif tool_in is not None:
                    try:
                        in_str = slice_utf8_bytes(
                            json.dumps(tool_in, ensure_ascii=False, separators=(",", ":")),
                            MAX_TOOL_INPUT_BYTES,
                        )
                    except Exception:
                        in_str = ""
                capped_out = slice_utf8_bytes(tool_out, MAX_TOOL_OUTPUT_BYTES)
                pieces = [x for x in (tool_name, in_str, capped_out) if x]
                if pieces:
                    out.append(("tool", "\n".join(pieces)))

    merged_text = "\n".join(text_chunks).strip()
    if merged_text:
        out.insert(0, (role, merged_text))
    return out


def sync_session_file(
    conn: sqlite3.Connection,
    file_path: str,
    id_to_slug: dict[str, str],
    session_to_ast: dict[str, tuple[str, str]],
) -> tuple[str, int]:
    """增量同步单个会话 JSON 文件。返回 (status: 'indexed'|'skipped'|'removed', doc_count)。"""
    abs_path = os.path.abspath(file_path)
    if not os.path.isfile(abs_path):
        removed = delete_file_docs(conn, abs_path)
        return ("removed" if removed > 0 else "skipped"), 0

    st = os.stat(abs_path)
    mtime_ns = st.st_mtime_ns
    size = st.st_size

    existing = conn.execute(
        "SELECT mtime_ns, size, session_id, assistant_id, assistant_slug FROM indexed_files WHERE file_path = ?",
        (abs_path,),
    ).fetchone()
    if existing is not None and existing["mtime_ns"] == mtime_ns and existing["size"] == size:
        # 若助理注册表中的归属关系发生变化，仍需要补同步元信息
        mapped = session_to_ast.get(existing["session_id"])
        if mapped is None or (mapped[0] == existing["assistant_id"] and mapped[1] == existing["assistant_slug"]):
            return "skipped", 0

    try:
        with open(abs_path, "r", encoding="utf-8") as fh:
            rec = json.load(fh)
    except Exception:
        return "skipped", 0
    if not isinstance(rec, dict):
        return "skipped", 0

    session_id = str(rec.get("id") or "").strip()
    if not session_id:
        return "skipped", 0

    session_title = str(rec.get("title") or "").strip()
    archived = 1 if rec.get("archived") else 0
    hidden = 1 if rec.get("hidden") else 0

    assistant_id = str(rec.get("assistantId") or "").strip()
    assistant_slug = id_to_slug.get(assistant_id, "") if assistant_id else ""
    if not assistant_id and session_id in session_to_ast:
        assistant_id, assistant_slug = session_to_ast[session_id]
    elif assistant_id and not assistant_slug and session_id in session_to_ast:
        assistant_slug = session_to_ast[session_id][1]

    delete_file_docs(conn, abs_path)

    doc_count = 0
    messages = rec.get("messages") or []
    if isinstance(messages, list):
        for idx, msg in enumerate(messages):
            if not isinstance(msg, dict):
                continue
            msg_id = str(msg.get("id") or f"m_{idx}").strip()
            ts = int(msg.get("createdAt") or rec.get("updatedAt") or 0)
            for role, content in extract_session_message_docs(msg):
                insert_doc_row(
                    conn,
                    file_path=abs_path,
                    source_type="session",
                    session_id=session_id,
                    assistant_id=assistant_id,
                    assistant_slug=assistant_slug,
                    session_title=session_title,
                    archived=archived,
                    hidden=hidden,
                    message_id=msg_id,
                    role=role,
                    timestamp=ts,
                    content=content,
                )
                doc_count += 1

    conn.execute(
        """
        INSERT INTO indexed_files (
            file_path, source_type, session_id, assistant_id, assistant_slug,
            session_title, archived, hidden, mtime_ns, size, updated_at
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        """,
        (
            abs_path,
            "session",
            session_id,
            assistant_id,
            assistant_slug,
            session_title,
            archived,
            hidden,
            mtime_ns,
            size,
            int(time.time() * 1000),
        ),
    )
    return "indexed", doc_count


def parse_worklog_ts(line: str, fallback_ms: int) -> int:
    m = WORKLOG_TS_RE.match(line)
    if not m:
        return fallback_ms
    try:
        dt = datetime.datetime.strptime(m.group(1), "%Y-%m-%d %H:%M").replace(tzinfo=TZ)
        return int(dt.timestamp() * 1000)
    except Exception:
        return fallback_ms


def sync_markdown_doc(
    conn: sqlite3.Connection,
    file_path: str,
    slug_to_id: dict[str, str],
) -> tuple[str, int]:
    """增量同步单个助理 memory.md 或 worklog.md 文件。"""
    abs_path = os.path.abspath(file_path)
    if not os.path.isfile(abs_path):
        removed = delete_file_docs(conn, abs_path)
        return ("removed" if removed > 0 else "skipped"), 0

    base = os.path.basename(abs_path).lower()
    if base == "memory.md":
        source_type = "memory"
    elif base == "worklog.md":
        source_type = "worklog"
    else:
        return "skipped", 0

    slug = os.path.basename(os.path.dirname(abs_path)).strip()
    assistant_id = slug_to_id.get(slug.lower(), "")

    st = os.stat(abs_path)
    mtime_ns = st.st_mtime_ns
    size = st.st_size

    existing = conn.execute(
        "SELECT mtime_ns, size, assistant_id, assistant_slug FROM indexed_files WHERE file_path = ?",
        (abs_path,),
    ).fetchone()
    if (
        existing is not None
        and existing["mtime_ns"] == mtime_ns
        and existing["size"] == size
        and existing["assistant_id"] == assistant_id
        and existing["assistant_slug"] == slug
    ):
        return "skipped", 0

    try:
        with open(abs_path, "r", encoding="utf-8", errors="replace") as fh:
            raw_text = fh.read()
    except OSError:
        return "skipped", 0

    delete_file_docs(conn, abs_path)

    fallback_ms = int(st.st_mtime * 1000)
    doc_count = 0
    for idx, raw_line in enumerate(raw_text.splitlines()):
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        ts = parse_worklog_ts(line, fallback_ms) if source_type == "worklog" else fallback_ms
        insert_doc_row(
            conn,
            file_path=abs_path,
            source_type=source_type,
            session_id="",
            assistant_id=assistant_id,
            assistant_slug=slug,
            session_title="",
            archived=0,
            hidden=0,
            message_id=f"{source_type}_{idx + 1}",
            role=source_type,
            timestamp=ts,
            content=line,
        )
        doc_count += 1

    conn.execute(
        """
        INSERT INTO indexed_files (
            file_path, source_type, session_id, assistant_id, assistant_slug,
            session_title, archived, hidden, mtime_ns, size, updated_at
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        """,
        (
            abs_path,
            source_type,
            "",
            assistant_id,
            slug,
            "",
            0,
            0,
            mtime_ns,
            size,
            int(time.time() * 1000),
        ),
    )
    return "indexed", doc_count


def cmd_sync(args) -> dict:
    t0 = time.perf_counter()
    id_to_slug, slug_to_id, session_to_ast = load_assistant_maps(args.assistants_store)
    conn = open_db(args.db, create=True)
    scanned = 0
    indexed = 0
    skipped = 0
    removed = 0

    try:
        with conn:
            if args.session_file:
                scanned = 1
                st, _ = sync_session_file(conn, args.session_file, id_to_slug, session_to_ast)
                if st == "indexed":
                    indexed += 1
                elif st == "removed":
                    removed += 1
                else:
                    skipped += 1
            elif args.doc_file:
                scanned = 1
                st, _ = sync_markdown_doc(conn, args.doc_file, slug_to_id)
                if st == "indexed":
                    indexed += 1
                elif st == "removed":
                    removed += 1
                else:
                    skipped += 1
            else:
                seen_paths: set[str] = set()
                chats_root = Path(args.chats_dir)
                if chats_root.is_dir():
                    for root, dirs, files in os.walk(chats_root):
                        dirs[:] = [d for d in dirs if not d.startswith(".")]
                        for fn in files:
                            if not fn.endswith(".json") or fn.endswith(".tmp"):
                                continue
                            fp = os.path.abspath(os.path.join(root, fn))
                            seen_paths.add(fp)
                            scanned += 1
                            st, _ = sync_session_file(conn, fp, id_to_slug, session_to_ast)
                            if st == "indexed":
                                indexed += 1
                            else:
                                skipped += 1

                ast_root = Path(args.assistants_dir)
                if ast_root.is_dir():
                    for entry in sorted(ast_root.iterdir()):
                        if not entry.is_dir() or entry.name.startswith("."):
                            continue
                        for doc_name in ("memory.md", "worklog.md"):
                            dp = entry / doc_name
                            if dp.is_file():
                                fp = os.path.abspath(str(dp))
                                seen_paths.add(fp)
                                scanned += 1
                                st, _ = sync_markdown_doc(conn, fp, slug_to_id)
                                if st == "indexed":
                                    indexed += 1
                                else:
                                    skipped += 1

                # 清理磁盘上已被删除或自动清理的陈旧索引条目
                tracked = [r["file_path"] for r in conn.execute("SELECT file_path FROM indexed_files").fetchall()]
                for fp in tracked:
                    if fp not in seen_paths:
                        delete_file_docs(conn, fp)
                        removed += 1

        total_docs = conn.execute("SELECT COUNT(*) FROM docs").fetchone()[0]
        trigram_docs = conn.execute("SELECT COUNT(*) FROM docs WHERE in_trigram = 1").fetchone()[0]
    finally:
        conn.close()

    db_bytes = os.path.getsize(args.db) if os.path.isfile(args.db) else 0
    elapsed_ms = round((time.perf_counter() - t0) * 1000.0, 2)
    return {
        "ok": True,
        "db": args.db,
        "scanned": scanned,
        "indexed": indexed,
        "skipped": skipped,
        "removed": removed,
        "docs": total_docs,
        "trigramDocs": trigram_docs,
        "dbBytes": db_bytes,
        "elapsedMs": elapsed_ms,
    }


def quote_fts_term(term: str) -> str:
    return '"' + term.replace('"', '""') + '"'


def build_snippet(text: str, first_term: str, max_chars: int = 180) -> str:
    clean = " ".join((text or "").strip().split())
    if len(clean) <= max_chars:
        return clean
    low = clean.lower()
    needle = (first_term or "").lower()
    pos = low.find(needle) if needle else -1
    if pos < 0:
        return clean[:max_chars] + "…"
    start = max(0, pos - max_chars // 3)
    end = start + max_chars
    if end > len(clean):
        end = len(clean)
        start = max(0, end - max_chars)
    prefix = "…" if start > 0 else ""
    suffix = "…" if end < len(clean) else ""
    return prefix + clean[start:end] + suffix


def build_scope_sql(
    assistant: str,
    session_ids: list[str],
    source: str,
    include_hidden: bool,
    include_tools: bool,
) -> tuple[str, list]:
    clauses: list[str] = []
    params: list = []

    if source and source != "all":
        clauses.append("d.source_type = ?")
        params.append(source)

    if not include_hidden:
        clauses.append("d.hidden = 0")

    if not include_tools:
        clauses.append("d.role != 'tool'")

    ast = (assistant or "").strip()
    sids = [s.strip() for s in (session_ids or []) if s.strip()]
    if ast or sids:
        or_parts: list[str] = []
        if ast:
            or_parts.append("d.assistant_id = ?")
            params.append(ast)
            or_parts.append("LOWER(d.assistant_slug) = LOWER(?)")
            params.append(ast)
        if sids:
            placeholders = ",".join("?" for _ in sids)
            or_parts.append(f"d.session_id IN ({placeholders})")
            params.extend(sids)
        clauses.append("(" + " OR ".join(or_parts) + ")")

    where_sql = (" AND ".join(clauses)) if clauses else "1=1"
    return where_sql, params


def cmd_search(args) -> dict:
    t0 = time.perf_counter()
    query = (args.query or args.positional_query or "").strip()
    limit = max(1, min(100, int(args.limit or 20)))
    if not query:
        return {"query": "", "elapsedMs": 0.0, "hits": []}

    conn = open_db(args.db, create=False)
    try:
        terms = [t.strip() for t in query.split() if t.strip()]
        lower_terms = [t.lower() for t in terms]
        session_ids = [s.strip() for s in (args.session_ids or "").split(",") if s.strip()]
        include_tools = not args.no_tools
        where_sql, scope_params = build_scope_sql(
            args.assistant,
            session_ids,
            args.source,
            args.include_hidden,
            include_tools,
        )

        candidate_limit = max(limit * 8, 80)
        rows_by_id: dict[int, sqlite3.Row] = {}

        # 1. 中文及任意 >=3 字子串优先走 messages_fts_trigram 毫秒级命中
        long_terms = [t for t in terms if len(t) >= 3]
        if long_terms:
            tri_expr = " AND ".join(quote_fts_term(t) for t in long_terms)
            try:
                sql = f"""
                    SELECT d.*
                    FROM messages_fts_trigram t
                    JOIN docs d ON d.doc_id = t.rowid
                    WHERE messages_fts_trigram MATCH ? AND {where_sql}
                    ORDER BY d.timestamp DESC
                    LIMIT ?
                """
                for r in conn.execute(sql, [tri_expr, *scope_params, candidate_limit]).fetchall():
                    rows_by_id[r["doc_id"]] = r
            except sqlite3.OperationalError:
                pass

        # 2. 主全文表 messages_fts（unicode61）补齐英文词元、短编号及 8KB 截断工具输出命中
        fts_parts: list[str] = []
        for t in terms:
            qt = quote_fts_term(t)
            if t.isascii() and len(t) >= 2:
                fts_parts.append(f"{qt}*")
            else:
                fts_parts.append(qt)
        fts_expr = " AND ".join(fts_parts)
        try:
            sql = f"""
                SELECT d.*
                FROM messages_fts f
                JOIN docs d ON d.doc_id = f.rowid
                WHERE messages_fts MATCH ? AND {where_sql}
                ORDER BY d.timestamp DESC
                LIMIT ?
            """
            for r in conn.execute(sql, [fts_expr, *scope_params, candidate_limit]).fetchall():
                rows_by_id[r["doc_id"]] = r
        except sqlite3.OperationalError:
            pass

        # 3. 1~2 字超短中文词（trigram 需要 >=3 字、unicode61 无法切分连续中文）走索引范围内精准 LIKE 兜底
        has_short_term = any(len(t) < 3 for t in terms)
        if has_short_term and len(rows_by_id) < limit * 2:
            like_clauses = []
            like_params = []
            for lt in lower_terms:
                esc_lt = lt.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_")
                like_clauses.append("(LOWER(d.content) LIKE ? ESCAPE '\\' OR LOWER(d.session_title) LIKE ? ESCAPE '\\')")
                pat = f"%{esc_lt}%"
                like_params.extend([pat, pat])
            sql = f"""
                SELECT d.*
                FROM docs d
                WHERE {where_sql} AND {' AND '.join(like_clauses)}
                ORDER BY d.timestamp DESC
                LIMIT ?
            """
            for r in conn.execute(sql, [*scope_params, *like_params, candidate_limit]).fetchall():
                rows_by_id[r["doc_id"]] = r

        hits = []
        for r in rows_by_id.values():
            content = r["content"] or ""
            title = r["session_title"] or ""
            haystack = (content + "\n" + title).lower()
            if not all(lt in haystack for lt in lower_terms):
                continue

            src = r["source_type"]
            role = r["role"]
            if src == "memory":
                score = 100
            elif src == "worklog":
                score = 80
            elif role == "tool":
                score = 25
            else:
                score = 50

            low_content = content.lower()
            low_title = title.lower()
            for lt in lower_terms:
                if lt in low_title:
                    score += 12
                cnt = low_content.count(lt)
                if cnt > 0:
                    score += 10
                    if cnt > 1:
                        score += 3

            hit = {
                "source": src,
                "snippet": build_snippet(content, terms[0], 180),
                "timestamp": int(r["timestamp"] or 0),
                "score": score,
            }
            if r["session_id"]:
                hit["sessionId"] = r["session_id"]
            if title:
                hit["sessionTitle"] = title
            if r["archived"]:
                hit["archived"] = True
            if r["message_id"] and src == "session":
                hit["messageId"] = r["message_id"]
            if role and src == "session":
                hit["role"] = role
            hits.append(hit)

        hits.sort(key=lambda x: (x["score"], x["timestamp"]), reverse=True)
        hits = hits[:limit]
    finally:
        conn.close()

    elapsed_ms = round((time.perf_counter() - t0) * 1000.0, 2)
    return {"query": query, "elapsedMs": elapsed_ms, "hits": hits}


def cmd_stats(args) -> dict:
    conn = open_db(args.db, create=False)
    try:
        files_cnt = conn.execute("SELECT COUNT(*) FROM indexed_files").fetchone()[0]
        docs_cnt = conn.execute("SELECT COUNT(*) FROM docs").fetchone()[0]
        tri_cnt = conn.execute("SELECT COUNT(*) FROM docs WHERE in_trigram = 1").fetchone()[0]
        tool_cnt = conn.execute("SELECT COUNT(*) FROM docs WHERE role = 'tool'").fetchone()[0]
        hidden_cnt = conn.execute("SELECT COUNT(*) FROM docs WHERE hidden = 1").fetchone()[0]
    finally:
        conn.close()
    db_bytes = os.path.getsize(args.db) if os.path.isfile(args.db) else 0
    wal_path = args.db + "-wal"
    wal_bytes = os.path.getsize(wal_path) if os.path.isfile(wal_path) else 0
    return {
        "db": args.db,
        "sqliteVersion": sqlite3.sqlite_version,
        "files": files_cnt,
        "docs": docs_cnt,
        "trigramDocs": tri_cnt,
        "toolDocs": tool_cnt,
        "hiddenDocs": hidden_cnt,
        "dbBytes": db_bytes,
        "walBytes": wal_bytes,
    }


def main() -> int:
    default_db = os.environ.get("LINK_FTS_DB", "").strip() or DEFAULT_DB_PATH
    default_chats = os.environ.get("AGENTHUB_CHATS_DIR", "").strip() or DEFAULT_CHATS_DIR
    default_ast_dir = os.environ.get("AGENTHUB_ASSISTANTS_DIR", "").strip() or DEFAULT_ASSISTANTS_DIR
    default_ast_store = os.environ.get("AGENTHUB_ASSISTANTS_PATH", "").strip() or DEFAULT_ASSISTANTS_STORE

    parser = argparse.ArgumentParser(
        prog="link-fts",
        description="Link Hub 双 FTS5（unicode61 + trigram）中英文跨窗秒搜索引工具",
    )
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_sync = sub.add_parser("sync", help="全量或单文件增量同步 FTS5 搜索索引")
    p_sync.add_argument("--db", default=default_db, help="SQLite 索引文件路径")
    p_sync.add_argument("--chats-dir", default=default_chats, help="会话 JSON 根目录")
    p_sync.add_argument("--assistants-dir", default=default_ast_dir, help="助理记忆/工作日志根目录")
    p_sync.add_argument("--assistants-store", default=default_ast_store, help="hub-assistants.json 路径")
    p_sync.add_argument("--session-file", default="", help="仅快速增量同步单个会话 JSON 文件")
    p_sync.add_argument("--doc-file", default="", help="仅快速增量同步单个 memory.md / worklog.md 文件")
    p_sync.add_argument("--json", action="store_true", help="输出 JSON 结果")

    p_search = sub.add_parser("search", help="使用双 FTS5 索引执行毫秒级中英文跨窗搜索")
    p_search.add_argument("positional_query", nargs="?", default="", help="可选位置参数查询词")
    p_search.add_argument("-q", "--query", default="", help="查询关键词（支持多词空格分隔）")
    p_search.add_argument("--db", default=default_db, help="SQLite 索引文件路径")
    p_search.add_argument("--assistant", default="", help="按助理 ID 或 slug 过滤")
    p_search.add_argument("--session-ids", default="", help="按逗号分隔的会话 ID 过滤")
    p_search.add_argument("--source", choices=["all", "session", "memory", "worklog"], default="all", help="来源类型过滤")
    p_search.add_argument("--limit", type=int, default=20, help="返回条数上限（默认 20）")
    p_search.add_argument("--include-hidden", action="store_true", help="包含隐藏自动化会话")
    p_search.add_argument("--no-tools", action="store_true", help="排除工具调用输出条目")
    p_search.add_argument("--json", action="store_true", help="输出 JSON 结果")

    p_stats = sub.add_parser("stats", help="查看 FTS5 索引库统计信息与磁盘占用")
    p_stats.add_argument("--db", default=default_db, help="SQLite 索引文件路径")
    p_stats.add_argument("--json", action="store_true", help="输出 JSON 结果")

    args = parser.parse_args()
    try:
        if args.cmd == "sync":
            res = cmd_sync(args)
            if args.json:
                print(json.dumps(res, ensure_ascii=False))
            else:
                print(
                    f"FTS5 同步完成: 扫描 {res['scanned']} 文件 | 更新 {res['indexed']} | 跳过 {res['skipped']} "
                    f"| 清理 {res['removed']} | 总文档 {res['docs']} (trigram {res['trigramDocs']}) "
                    f"| 体积 {res['dbBytes'] / 1024:.1f} KiB | 耗时 {res['elapsedMs']} ms"
                )
            return 0

        if args.cmd == "search":
            res = cmd_search(args)
            if args.json:
                print(json.dumps(res, ensure_ascii=False))
            else:
                hits = res.get("hits") or []
                print(f"检索「{res['query']}」共命中 {len(hits)} 条（耗时 {res['elapsedMs']} ms）:")
                for h in hits:
                    ts_str = "-"
                    if h.get("timestamp"):
                        ts_str = datetime.datetime.fromtimestamp(h["timestamp"] / 1000.0, tz=TZ).strftime("%Y-%m-%d %H:%M")
                    loc = h.get("source")
                    if loc == "session":
                        loc = f"会话:{h.get('sessionTitle') or h.get('sessionId', '')}"
                    print(f"- [{loc} | {ts_str} | score={h.get('score')}] {h.get('snippet')}")
            return 0

        if args.cmd == "stats":
            res = cmd_stats(args)
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                print(
                    f"SQLite {res['sqliteVersion']} | 文件 {res['files']} | 文档 {res['docs']} "
                    f"(trigram={res['trigramDocs']}, tool={res['toolDocs']}, hidden={res['hiddenDocs']}) "
                    f"| DB={res['dbBytes'] / 1024:.1f} KiB (WAL={res['walBytes'] / 1024:.1f} KiB)"
                )
            return 0
    except Exception as exc:
        print(f"错误: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
