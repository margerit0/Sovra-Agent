"""ADR 002：用合成工单隔离观察 SQLite 锁与提交行为。"""

import multiprocessing
import os
import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path


ACTIVE = (1, 8, 1)
STOPPED = (0, 9, 0)
READ = "SELECT active, epoch, pending FROM ticket"
STOP = "UPDATE ticket SET active=0, epoch=epoch+1, pending=0 WHERE active=1"
REQUEUE = "UPDATE ticket SET pending=1 WHERE active=1 AND epoch=8"


def connect(path):
    return closing(sqlite3.connect(path, isolation_level=None, timeout=0.05))


def initialize(db, journal, sync):
    mode = db.execute(f"PRAGMA journal_mode={journal}").fetchone()[0]
    db.execute(f"PRAGMA synchronous={sync}")
    level = db.execute("PRAGMA synchronous").fetchone()[0]
    if mode != journal or level != {"FULL": 2, "EXTRA": 3}[sync]:
        raise RuntimeError((mode, level))
    db.execute("CREATE TABLE ticket(active INTEGER, epoch INTEGER, pending INTEGER)")
    db.execute("INSERT INTO ticket VALUES(?, ?, ?)", ACTIVE)


def try_stop(db):
    steps = {"BEGIN": "BEGIN IMMEDIATE", "UPDATE": STOP, "COMMIT": "COMMIT"}
    for stage, sql in steps.items():
        try:
            db.execute(sql)
        except sqlite3.OperationalError as error:
            if error.sqlite_errorcode != sqlite3.SQLITE_BUSY:
                raise
            if db.in_transaction:
                db.execute("ROLLBACK")
            return stage + "_BUSY"
    return "OK"


def stop_and_exit(path, commit):
    db = sqlite3.connect(path, isolation_level=None)
    db.execute("PRAGMA synchronous=FULL")
    db.execute("BEGIN IMMEDIATE")
    db.execute(STOP)
    if commit:
        db.execute("COMMIT")
    os._exit(23)


class StopTest(unittest.TestCase):
    def check_reopen(self, path, expected):
        with connect(path) as db:
            self.assertEqual(db.execute(READ).fetchone(), expected)
            if expected == STOPPED:
                self.assertEqual(db.execute(REQUEUE).rowcount, 0)

    def test_locks(self):
        for journal, sync in (("delete", "FULL"), ("delete", "EXTRA"), ("wal", "FULL")):
            cases = {
                "none": "OK",
                "reader": "OK" if journal == "wal" else "COMMIT_BUSY",
                "writer": "BEGIN_BUSY",
            }
            for holder, expected in cases.items():
                for repeat in range(10):
                    with self.subTest(mode=(journal, sync), holder=holder, repeat=repeat):
                        self.check_locks(journal, sync, holder, expected)

    def check_locks(self, journal, sync, holder, expected):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "control.db"
            with connect(path) as writer, connect(path) as other:
                initialize(writer, journal, sync)
                other.execute("BEGIN IMMEDIATE" if holder == "writer" else "BEGIN")
                self.assertEqual(other.execute(READ).fetchone(), ACTIVE)
                if holder == "none":
                    other.execute("ROLLBACK")
                self.assertEqual(try_stop(writer), expected)
                if other.in_transaction:
                    # WAL 提交后，已打开的历史快照仍可能显示旧授权。
                    self.assertEqual(other.execute(READ).fetchone(), ACTIVE)
                    other.execute("ROLLBACK")
                state = STOPPED if expected == "OK" else ACTIVE
                self.assertEqual(other.execute(READ).fetchone(), state)
            self.check_reopen(path, state)

    def test_process_exit(self):
        for commit in (False, True):
            with self.subTest(commit=commit), tempfile.TemporaryDirectory() as folder:
                path = Path(folder) / "control.db"
                with connect(path) as db:
                    initialize(db, "wal", "FULL")
                # 子进程跳过连接关闭和解释器清理，父进程只按磁盘记录核对。
                child = multiprocessing.get_context("spawn").Process(
                    target=stop_and_exit, args=(path, commit)
                )
                child.start()
                child.join(timeout=10)
                if child.is_alive():
                    child.terminate()
                    child.join()
                    self.fail("写进程超时")
                self.assertEqual(child.exitcode, 23)
                self.check_reopen(path, STOPPED if commit else ACTIVE)


if __name__ == "__main__":
    print("SQLite", sqlite3.sqlite_version)
    unittest.main()
