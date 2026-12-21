from __future__ import annotations

import argparse
import os
import sqlite3
from datetime import datetime
from pathlib import Path
from typing import Any
from zoneinfo import ZoneInfo

import psycopg
from psycopg import sql


IDENTITY_TABLES = {"sunny_mailboxes": "mailbox", "sunny_accounts": "account", "sunny_sessions": "session"}

TABLES = [
    "configs", "accounts", "account_overviews", "account_credentials",
    "provider_accounts", "provider_resources", "provider_definitions", "provider_settings",
    "platform_capability_overrides", "task_logs", "tasks", "task_events", "proxies",
    "sms_pool_blacklist", "sunny_mailbox_groups", "sunny_mailboxes", "sunny_phones",
    "sunny_proxies", "sunny_accounts", "sunny_sessions", "sunny_configs",
    "sunny_sms_provider_options", "sunny_sms_provider_numbers", "audit_logs",
    "audit_settings", "audit_export_jobs",
]


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Migrate SunnyRegister SQLite data to PostgreSQL")
    parser.add_argument("--sqlite", required=True, help="Path to the source SQLite database")
    parser.add_argument("--postgres", default=os.getenv("DATABASE_URL", ""), help="Target PostgreSQL URL")
    parser.add_argument("--batch-size", type=int, default=500)
    parser.add_argument("--allow-non-empty", action="store_true", help="Skip conflicting rows in a non-empty target")
    return parser.parse_args()


def sqlite_columns(conn: sqlite3.Connection, table: str) -> list[str]:
    return [str(row[1]) for row in conn.execute(f'PRAGMA table_info("{table}")')]


def postgres_columns(conn: psycopg.Connection, table: str) -> dict[str, str]:
    rows = conn.execute(
        "select column_name, data_type from information_schema.columns where table_schema=current_schema() and table_name=%s order by ordinal_position",
        (table,),
    ).fetchall()
    return {str(name): str(kind) for name, kind in rows}


def normalize(value: Any, data_type: str) -> Any:
    if value is None:
        return None
    if data_type == "boolean":
        if isinstance(value, str):
            return value.strip().casefold() not in {"", "0", "false", "f", "no", "n", "off"}
        return bool(value)
    if data_type.startswith("timestamp") and isinstance(value, str):
        raw = value.strip()
        if not raw:
            return None
        try:
            parsed = datetime.fromisoformat(raw.replace("Z", "+00:00"))
            if parsed.tzinfo is None:
                parsed = parsed.replace(tzinfo=ZoneInfo("Asia/Shanghai"))
            return parsed
        except ValueError:
            return value
    return value


def target_has_data(conn: psycopg.Connection) -> list[str]:
    populated: list[str] = []
    for table in TABLES:
        if not postgres_columns(conn, table):
            continue
        if conn.execute(sql.SQL("select exists(select 1 from {} limit 1)").format(sql.Identifier(table))).fetchone()[0]:
            populated.append(table)
    return populated


def reset_sequence(conn: psycopg.Connection, table: str, columns: list[str]) -> None:
    if "id" not in columns:
        return
    sequence = conn.execute("select pg_get_serial_sequence(%s, 'id')", (table,)).fetchone()[0]
    if sequence:
        conn.execute(
            sql.SQL("select setval(%s, coalesce((select max(id) from {}), 1), (select count(*) > 0 from {}))").format(
                sql.Identifier(table), sql.Identifier(table)
            ),
            (sequence,),
        )


def migrate_table(source: sqlite3.Connection, target: psycopg.Connection, table: str, batch_size: int, upsert: bool) -> int:
    source_cols = sqlite_columns(source, table)
    target_cols = postgres_columns(target, table)
    staged = table in IDENTITY_TABLES
    columns = [name for name in source_cols if name in target_cols]
    expressions = [f'"{name}"' for name in columns]
    if staged and "open_airt" in source_cols and "openai_rt" in target_cols:
        if "openai_rt" in columns:
            expressions[columns.index("openai_rt")] = "coalesce(nullif(openai_rt,''),open_airt)"
        else:
            columns.append("openai_rt")
            expressions.append("open_airt")
    if not columns:
        return 0
    query = f'SELECT {", ".join(expressions)} FROM "{table}"'
    conflict = sql.SQL(" ON CONFLICT DO NOTHING") if upsert and not staged else sql.SQL("")
    dest = sql.Identifier("pg_temp", table.replace("sunny_", "sunny_old_")) if staged else sql.Identifier(table)
    insert = sql.SQL("INSERT INTO {} ({}) VALUES ({})").format(
        dest,
        sql.SQL(", ").join(map(sql.Identifier, columns)),
        sql.SQL(", ").join(sql.Placeholder() for _ in columns),
    ) + conflict
    total = 0
    cursor = source.execute(query)
    while rows := cursor.fetchmany(max(1, batch_size)):
        values = [tuple(normalize(row[index], target_cols[name]) for index, name in enumerate(columns)) for row in rows]
        with target.cursor() as target_cursor:
            target_cursor.executemany(insert, values)
        total += len(values)
    if not staged:
        reset_sequence(target, table, columns)
    elif sqlite_columns(source, "sqlite_sequence"):
        last = source.execute("SELECT seq FROM sqlite_sequence WHERE name=?", (table,)).fetchone()
        if last:
            target.execute("INSERT INTO pg_temp.sunny_old_sequences(kind,high_water) VALUES(%s,%s)",
                           (IDENTITY_TABLES[table], last[0]))
    return total


def migrate_database(source: sqlite3.Connection, target: psycopg.Connection, batch_size: int, allow_non_empty: bool) -> dict[str, int]:
    # Keep staging, merging and the other business tables in one transaction.
    with target.transaction():
        target.execute("SELECT pg_advisory_xact_lock(hashtext('sunnyregister.schema'))")
        if not postgres_columns(target, "sunny_identities"):
            raise SystemExit("Run the current Go backend with --migrate-only before importing SQLite data")
        populated = target_has_data(target)
        if populated and not allow_non_empty:
            raise SystemExit("PostgreSQL target is not empty: " + ", ".join(populated))
        counts: dict[str, int] = {}
        target.execute("SELECT sunny_stage_identities()")
        for table in TABLES:
            if not sqlite_columns(source, table) or not postgres_columns(target, table):
                continue
            count = migrate_table(source, target, table, batch_size, allow_non_empty)
            if table not in IDENTITY_TABLES:
                counts[table] = count
            print(f"{table}: {count}" + (" staged" if table in IDENTITY_TABLES else ""))
        counts["sunny_identities"] = target.execute(
            "SELECT sunny_import_identities(%s)", (allow_non_empty,),
        ).fetchone()[0]
        print(f"sunny_identities: {counts['sunny_identities']} inserted")
        return counts


def main() -> None:
    args = parse_args()
    source_path = Path(args.sqlite).expanduser().resolve()
    if not source_path.is_file():
        raise SystemExit(f"SQLite source does not exist: {source_path}")
    if not args.postgres.startswith(("postgres://", "postgresql://")):
        raise SystemExit("--postgres or DATABASE_URL must be a PostgreSQL URL")
    source = sqlite3.connect(f"file:{source_path.as_posix()}?mode=ro", uri=True)
    try:
        with psycopg.connect(args.postgres) as target:
            counts = migrate_database(source, target, args.batch_size, args.allow_non_empty)
            target.execute("ANALYZE sunny_identities")
        print(f"Migration completed: {sum(counts.values())} rows across {len(counts)} tables")
    finally:
        source.close()


if __name__ == "__main__":
    main()
