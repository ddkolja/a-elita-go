#!/usr/bin/env python3
"""Golden-набор для правил распознавания (план 4.1).

Шаг 1 (read-only на продe): выгрузить тексты извлечений + имена фирм + дату получения.
Шаг 2 (локально): прогнать rules.facts_from_text / periods.decide_period из prod-source
и записать ожидаемый результат для каждого документа.

    python3 scripts/export_golden.py fetch   # ssh sniper psql → testdata/golden/raw.json
    python3 scripts/export_golden.py build   # raw.json → testdata/golden/<sha>.json

Набор содержит реальные документы — в .gitignore (Q3 об обезличивании не решён).
"""
from __future__ import annotations

import hashlib
import json
import pathlib
import shlex
import subprocess
import sys
import types

ROOT = pathlib.Path(__file__).resolve().parent.parent
OUT = ROOT / "testdata" / "golden"
LEGACY = ROOT.parent / "prod-source" / "app" / "documents" / "recognition"

SQL = """
set search_path=prod_53bdf7e;
select coalesce(json_agg(row_to_json(x)), '[]') from (
  select e.document_id::text as document_id, e.file_sha256, e.engine, e.text,
         f.original_name, r.received_at::date::text as received_at,
         (select coalesce(array_agg(fm.name), '{}') from firms fm where fm.tenant_id=r.tenant_id and fm.id=r.firm_id) as firms,
         (select coalesce(json_object_agg(fa.field, json_build_object('value', fa.value, 'confidence', fa.confidence::float)), '{}')
            from document_facts fa where fa.tenant_id=r.tenant_id and fa.document_id=r.id and fa.source<>'user') as db_facts
  from document_extractions e
  join document_records r on r.id=e.document_id and r.tenant_id=e.tenant_id
  join stored_files f on f.tenant_id=r.tenant_id and f.id=r.file_id
  where length(e.text) > 0
) x;
"""


def fetch() -> None:
    OUT.mkdir(parents=True, exist_ok=True)
    cmd = "psql -p 5433 -d crm -At -c " + shlex.quote(SQL)
    out = subprocess.run(["ssh", "sniper", cmd], check=True, capture_output=True, text=True).stdout
    lines = [ln for ln in out.splitlines() if ln.startswith("[")]
    (OUT / "raw.json").write_text(lines[-1], encoding="utf-8")
    print(f"raw.json: {len(json.loads(lines[-1]))} documents")


def build() -> None:
    sys.path.insert(0, str(LEGACY.parents[2]))  # корень prod-source, чтобы импортировался пакет app
    # Пакет загружаем без __init__ (он тянет pipeline → psycopg): пустая оболочка с __path__.
    pkg = types.ModuleType("recognition")
    pkg.__path__ = [str(LEGACY)]
    sys.modules["recognition"] = pkg
    from recognition import periods, rules  # noqa: E402  (после sys.path)
    raw = json.loads((OUT / "raw.json").read_text(encoding="utf-8"))
    n = 0
    for row in raw:
        facts = rules.facts_from_text(row["text"], row["original_name"], row["firms"])
        doc_date = None
        if facts.get("doc_date"):
            y, m, d = map(int, facts["doc_date"]["value"].split("-"))
            doc_date = periods.date(y, m, d)
        period_text = None
        if facts.get("period_text"):
            y, m, _ = map(int, facts["period_text"]["value"].split("-"))
            period_text = periods.date(y, m, 1)
        y, m, d = map(int, row["received_at"].split("-"))
        rp, src, review = periods.decide_period(doc_date, period_text, periods.date(y, m, d))
        sha = hashlib.sha256(row["text"].encode("utf-8")).hexdigest()
        (OUT / f"{sha[:16]}.json").write_text(json.dumps({
            "sha256": sha, "engine": row["engine"], "original_name": row["original_name"],
            "firms": row["firms"], "received_at": row["received_at"],
            "expected": {"facts": facts, "period": {"reporting_period": rp.isoformat(), "source": src, "needs_review": review}},
            "db_facts": row["db_facts"], "text": row["text"],
        }, ensure_ascii=False), encoding="utf-8")
        n += 1
    print(f"golden: {n} files in {OUT}")


if __name__ == "__main__":
    {"fetch": fetch, "build": build}[sys.argv[1]]()
