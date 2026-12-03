# Copyright (c) 2026 clxtch.dev
import json
import re
import unittest
from pathlib import Path
from typing import Any

import yaml
from jsonschema import Draft202012Validator, FormatChecker
from jsonschema.exceptions import ValidationError
from openapi_spec_validator import validate

ROOT = Path(__file__).resolve().parents[1]
OPENAPI = yaml.safe_load((ROOT / "contracts/openapi.yml").read_text(encoding="utf-8"))
WEBSOCKET = json.loads(
    (ROOT / "contracts/websocket.schema.json").read_text(encoding="utf-8")
)
MIGRATION = (ROOT / "db/migrations/0001_initial.sql").read_text(encoding="utf-8")
METHODS = {"get", "post", "put", "patch", "delete"}
IDENTIFIER = "00000000-0000-4000-8000-000000000001"
TIMESTAMP = "2026-12-03T12:00:00Z"


def frame_validator(schema_name: str) -> Draft202012Validator:
    return Draft202012Validator(
        {"$defs": WEBSOCKET["$defs"], "$ref": f"#/$defs/{schema_name}"},
        format_checker=FormatChecker(),
    )


class ContractTests(unittest.TestCase):
    def test_openapi_is_valid(self) -> None:
        validate(OPENAPI)

    def test_operations_have_known_permissions_and_durable_job_headers(self) -> None:
        permissions = set(re.findall(r"\('([a-z]+\.[a-z]+)'\)", MIGRATION))
        named_guards = {
            "public", "authenticated", "platform-admin", "refresh-session",
            "stream-ticket", "job-access",
        }
        for methods in OPENAPI["paths"].values():
            for method, operation in methods.items():
                if method not in METHODS:
                    continue
                with self.subTest(operation=operation["operationId"]):
                    permission = operation["x-clxtch-permission"]
                    self.assertIn(permission, permissions | named_guards)
                    if permission == "platform-admin":
                        self.assertEqual(operation["security"], [{"sessionCookie": []}])
                    response = operation["responses"].get("202")
                    if response is not None:
                        self.assertTrue(response["headers"]["Location"]["required"])
                        self.assertIn(
                            ("Idempotency-Key", "header", True),
                            [(p["name"], p["in"], p["required"])
                             for p in operation["parameters"]],
                        )

    def test_websocket_schema_and_shared_types(self) -> None:
        Draft202012Validator.check_schema(WEBSOCKET)
        for name in ("Player", "Telemetry"):
            self.assertEqual(
                WEBSOCKET["$defs"][name], OPENAPI["components"]["schemas"][name]
            )

    def test_console_cursor_and_frame_direction(self) -> None:
        client = frame_validator("ClientFrame")
        server = frame_validator("ServerFrame")
        resume = {
            "type": "resume",
            "consoleAfter": {"streamId": IDENTIFIER, "sequence": "9007199254740993"},
        }
        line: dict[str, Any] = {
            "type": "console.line", "channel": "console", "at": TIMESTAMP,
            "streamId": IDENTIFIER, "sequence": "9007199254740994",
            "payload": {"source": "stdout", "line": "Done", "truncated": False},
        }
        client.validate(resume)
        server.validate(line)
        with self.assertRaises(ValidationError):
            client.validate(line)
        with self.assertRaises(ValidationError):
            server.validate(resume)
        with self.assertRaises(ValidationError):
            server.validate({**line, "sequence": 9007199254740994})
        with self.assertRaises(ValidationError):
            server.validate({**line, "channel": "jobs"})

    def test_path_schema_rejects_traversal(self) -> None:
        path = OPENAPI["components"]["schemas"]["File"]["properties"]["path"]
        validator = Draft202012Validator(path)
        self.assertTrue(validator.is_valid("world/datapacks/example.zip"))
        for invalid in ("../outside", "world/../outside", "/root", "C:/tmp", "x//y", "x\\y"):
            with self.subTest(path=invalid):
                self.assertFalse(validator.is_valid(invalid))
