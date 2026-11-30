"""Tests for scripts/conformance_check.py (the guard around the conformance baseline)."""
import importlib.util
import json
import pathlib
import sys

import pytest

SCRIPT = pathlib.Path(__file__).resolve().parents[2] / "scripts" / "conformance_check.py"


def _load():
    spec = importlib.util.spec_from_file_location("conformance_check", SCRIPT)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def _write(root: pathlib.Path, scenario: str, checks: list) -> None:
    d = root / f"server-{scenario}-2026-01-01T00-00-00-000Z"
    d.mkdir()
    (d / "checks.json").write_text(json.dumps(checks))


def _run(monkeypatch, root: pathlib.Path) -> int:
    mod = _load()
    monkeypatch.setattr(sys, "argv", ["conformance_check.py", str(root)])
    return mod.main()


def test_missing_fixture_messages_are_allowed(tmp_path, monkeypatch):
    _write(tmp_path, "tools-call-simple-text", [
        {"id": "a", "status": "FAILURE", "errorMessage": 'unknown tool "test_simple_text"'},
        {"id": "b", "status": "FAILURE", "errorMessage": "Not testable: server does not list the diagnostic tool"},
        {"id": "c", "status": "SUCCESS"},
    ])
    assert _run(monkeypatch, tmp_path) == 0


@pytest.mark.parametrize("message", [
    "expected -32602; got -32601",
    "Header Mcp-Method missing but request accepted",
    "",
])
def test_real_failures_are_not_allowed(tmp_path, monkeypatch, capsys, message):
    _write(tmp_path, "server-stateless", [
        {"id": "real-check", "status": "FAILURE", "errorMessage": message},
    ])
    assert _run(monkeypatch, tmp_path) == 1
    assert "real-check" in capsys.readouterr().out


def test_one_real_failure_among_fixture_failures_still_fails(tmp_path, monkeypatch):
    _write(tmp_path, "server-stateless", [
        {"id": "f1", "status": "FAILURE", "errorMessage": "Not testable: no fixture"},
        {"id": "real", "status": "FAILURE", "errorMessage": "status 500"},
    ])
    assert _run(monkeypatch, tmp_path) == 1


def test_tasks_extension_scenarios_are_skipped(tmp_path, monkeypatch):
    # The Tasks extension is deliberately not implemented (issue #934).
    _write(tmp_path, "tasks-lifecycle", [
        {"id": "x", "status": "FAILURE", "errorMessage": "capabilities.extensions MUST be advertised"},
    ])
    assert _run(monkeypatch, tmp_path) == 0


def test_warnings_and_successes_are_ignored(tmp_path, monkeypatch):
    _write(tmp_path, "caching", [
        {"id": "w", "status": "WARNING", "errorMessage": "SHOULD do better"},
        {"id": "s", "status": "SUCCESS"},
    ])
    assert _run(monkeypatch, tmp_path) == 0
