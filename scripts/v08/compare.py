"""Offline V-08 comparison. No ledger, cloud client or production inputs."""
import json
import os
from decimal import Decimal
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

import cedarpy
import duckdb

HERE = Path(__file__).resolve().parent


def rebuild():
    with TemporaryDirectory() as tmp, duckdb.connect(":memory:", config={
        "autoinstall_known_extensions": "false", "autoload_known_extensions": "false"
    }) as db:
        dest = str(Path(tmp) / "events.parquet")
        db.execute("CREATE TABLE src AS SELECT DISTINCT * FROM read_csv(?, all_varchar=true)",
                   [str(HERE / "cost-fixture.csv")])
        if db.execute("""SELECT count(*) - count(distinct event) FROM src""").fetchone()[0]:
            raise ValueError("conflicting event")
        db.execute("""COPY (SELECT wp, attempt::integer AS n, independent,
            CASE WHEN currency='USD' THEN nullif(amount,'unknown')::DECIMAL(18,2)
            ELSE error('currency') END AS cost FROM src) TO ? (FORMAT PARQUET)""", [dest])
        return db.execute("""WITH stats AS (
            SELECT count(distinct wp) FILTER (independent='pass') AS accepted,
                   count(distinct wp) FILTER (independent='pass' AND n=1) AS first_pass,
                   count(*) AS attempts, sum(cost) AS known,
                   CASE WHEN count(cost)=count(*) THEN sum(cost) END AS total
            FROM read_parquet(?))
            SELECT *, total/nullif(accepted,0) FROM stats""", [dest]).fetchone()


def lookup(case, allowed):
    # Compare two local representations of one citation, with identical text
    # across scopes. Both must enforce the current decision even on a stale hit.
    docs = {(repo, "source", "1"): ("same text", f"fixture:{repo}/source@1")
            for repo in ("alpha", "private")}
    edges = {}
    for key, (_, source) in docs.items():
        repo, doc, version = key
        edges.setdefault(repo, {})[doc, version] = source
    if not allowed:
        return None, None
    scope = case["repo"], case["doc"], case["version"]
    exact = docs.get(scope, (None, None))[1]
    graph = edges.get(scope[0], {}).get(scope[1:])
    return exact, graph


def compare(case):
    opa = subprocess.run([os.environ["OPA"], "eval", "--stdin-input", "--format", "raw",
                          "-d", str(HERE / "review.rego"), "data.v08.allow"],
                         check=True, text=True, input=json.dumps({k: v for k, v in case.items() if k != "want"}), capture_output=True)
    result = cedarpy.is_authorized(request={
        "principal": f'User::"{case["actor"]}"', "action": f'Action::"{case["action"]}"',
        "resource": f'Repo::"{case["repo"]}"',
        "context": {k: case[k] for k in ("revoked", "doc", "version")}
    }, policies=(HERE / "review.cedar").read_text(), entities=[])
    if (result.diagnostics.errors or result.allowed != case["want"]
            or json.loads(opa.stdout) != case["want"]):
        raise ValueError(case["name"])
    hits = lookup(case, result.allowed)
    expected = "fixture:alpha/source@1" if case["want"] else None
    if hits != (expected, expected):
        raise ValueError(hits)
    print(case["name"], "OPA=Cedar", result.allowed, "local citation", expected)


if __name__ == "__main__":
    for run in range(2):
        row = rebuild()
        if row != (3, 2, 4, Decimal("0.60"), None, None):
            raise ValueError(row)
        print("build", run + 1, row)
    for item in json.loads((HERE / "review.json").read_text()):
        compare(item)
