import copy
import importlib.util
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("maintenance", Path(__file__).with_name("credential-maintenance.py"))
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)


class RotationTests(unittest.TestCase):
    def setUp(self):
        self.secret = {"metadata": {"uid": "id", "resourceVersion": "1"},
                       "data": {"LITELLM_MASTER_KEY": "b2xk", "LITELLM_SALT_KEY": "c2FsdA=="}}
        self.baseline = {"current_status": 200, "anonymous_status": 401, "aliases": ["local-private"]}

    def get(self, kind, namespace=None, name=None):
        if kind == "secret": return copy.deepcopy(self.secret)
        if kind == "secrets": return {"items": [self.secret]}
        return {"spec": {"replicas": 1, "template": {"spec": {"containers": [{"env": []}]}}}}

    def test_failed_probe_restores_old_key(self):
        changes = []
        def replace(secret, expected, value):
            self.assertEqual(self.secret["data"]["LITELLM_MASTER_KEY"], expected)
            changes.append(value)
            self.secret["data"]["LITELLM_MASTER_KEY"] = value
        with tempfile.TemporaryDirectory() as directory:
            with patch.object(m, "get", side_effect=self.get), patch.object(m, "new_backup", return_value=Path(directory)), \
                 patch.object(m, "replace_master", side_effect=replace), patch.object(m, "restart_gateway") as restart, \
                 patch.object(m, "report"), patch.object(m, "gateway_probe", side_effect=[self.baseline, RuntimeError(), self.baseline]):
                with self.assertRaises(RuntimeError): m.rotate_gateway()
                self.assertEqual(len(changes), 2)
                self.assertEqual(changes[-1], "b2xk")
                self.assertEqual(restart.call_count, 2)
                self.assertEqual(self.secret["data"]["LITELLM_SALT_KEY"], "c2FsdA==")

    def test_duplicate_credential_aborts_before_writes(self):
        original = self.get
        def get(kind, namespace=None, name=None):
            if kind == "secrets":
                duplicate = copy.deepcopy(self.secret)
                duplicate["metadata"]["uid"] = "other"
                return {"items": [self.secret, duplicate]}
            return original(kind, namespace, name)
        with patch.object(m, "get", side_effect=get), patch.object(m, "replace_master") as replace:
            with self.assertRaises(RuntimeError): m.rotate_gateway()
            replace.assert_not_called()

    def test_tool_error_never_echoes_captured_secret(self):
        result = subprocess.CompletedProcess([], 1, b"SENSITIVE", b"SENSITIVE")
        with patch.object(m.subprocess, "run", return_value=result):
            with self.assertRaises(RuntimeError) as failure:
                m.command(["fake"])
        self.assertNotIn("SENSITIVE", str(failure.exception))


if __name__ == "__main__":
    unittest.main()
