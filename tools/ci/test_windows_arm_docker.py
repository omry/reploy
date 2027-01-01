from __future__ import annotations

import json
from pathlib import PureWindowsPath
import unittest

import windows_arm_docker as engine


FOLDER = PureWindowsPath(r"D:\a\_temp\reploy-engine\shared")


class TranslateTests(unittest.TestCase):
    def translate(self, mounts):
        body = json.dumps({"Image": "fixture", "HostConfig": {"Mounts": mounts}}).encode()
        head = b"POST /v1.57/containers/create?name=one HTTP/1.1\r\nHost: docker\r\nContent-Length: %d" % len(body)
        head, _, body = engine.translate(head + b"\r\n\r\n" + body, FOLDER).partition(b"\r\n\r\n")
        self.assertIn(b"\r\nHost: docker\r\nContent-Length: %d" % len(body), head)
        config = json.loads(body)
        self.assertEqual(config["Image"], "fixture")
        return config["HostConfig"]["Mounts"]

    def test_shared_folder_is_found_below_the_mount(self):
        for source in (r"D:\a\_temp\reploy-engine\shared\run 1\probe", r"d:/A/_temp/reploy-engine/shared/run 1/probe"):
            self.assertEqual(
                self.translate([{"Type": "bind", "Source": source, "Target": "/probe", "ReadOnly": True}]),
                [{"Type": "bind", "Source": "/mnt/windows/run 1/probe", "Target": "/probe", "ReadOnly": True}],
            )

    def test_other_mounts_stay_unchanged(self):
        mounts = [
            {"Type": "bind", "Source": "/dev/null", "Target": "/masked"},
            {"Type": "bind", "Source": r"D:\a\_temp\reploy-engine\shared-not", "Target": "/other"},
            {"Type": "volume", "Source": "data", "Target": "/data"},
            {"Type": "tmpfs", "Target": "/tmp"},
        ]
        self.assertEqual(self.translate(mounts), mounts)

    def test_request_without_mounts(self):
        self.assertIsNone(self.translate(None))


if __name__ == "__main__":
    unittest.main()
