import socket
import struct
import sys
from pathlib import Path

import pytest

# 被测模块（communication/main/strategy）在 python-worker 根目录，加入导入路径
sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

# socket/线程统一超时兜底：回归时测试快速失败，而不是把 CI 挂死
SOCKET_TEST_TIMEOUT_SECONDS = 10


@pytest.fixture
def socket_pair():
    """一对已连接的 Unix socket：(Go 端, worker 端)。两端带超时兜底。"""
    go_side, worker_side = socket.socketpair()
    go_side.settimeout(SOCKET_TEST_TIMEOUT_SECONDS)
    worker_side.settimeout(SOCKET_TEST_TIMEOUT_SECONDS)
    yield go_side, worker_side
    go_side.close()
    worker_side.close()


@pytest.fixture
def make_bar():
    """构造合法 bar 消息的工厂，任何字段可覆盖。"""
    def _make(seq: int = 1, symbol: str = "AAPL", **overrides):
        bar = {
            "seq": seq,
            "symbol": symbol,
            "ts": 1_700_000_000_000,
            "o": 100.0,
            "h": 101.0,
            "l": 99.0,
            "c": 100.5,
            "v": 1_000_000,
            "account": {"cash": 1_000_000.0, "positions": {}},
        }
        bar.update(overrides)
        return bar
    return _make


def encode_frame(payload: bytes) -> bytes:
    """测试辅助：把负载编码为一帧（与 write_frame 相同的线缆格式）。"""
    return struct.pack("!I", len(payload)) + payload
