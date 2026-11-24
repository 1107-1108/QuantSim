"""Python worker ↔ Go 后端契约黄金样本一致性测试。

样本单一事实来源：仓库根 contract/（变更纪律见 contract/README.md）。
Go 侧对应测试：internal/worker/contract_test.go。
"""

import json
import socket
import struct
from datetime import datetime, timezone
from pathlib import Path

import pytest

from communication import MAX_FRAME_SIZE, read_frame
from conftest import encode_frame
from main import run


# tests/test_contract.py → parents[2] 为仓库根
CONTRACT_DIR = Path(__file__).resolve().parents[2] / "contract"


class RecordingStrategy:
    """记录收到的 bar，并按预设返回订单或抛异常。"""

    def __init__(self, orders=None, error=None):
        self.orders = [] if orders is None else orders
        self.error = error
        self.received_bars = []

    def on_bar(self, bar):
        self.received_bars.append(bar)
        if self.error is not None:
            raise self.error
        return self.orders


def load_sample_bytes(name):
    """按原始字节读入黄金样本（保留文件中的空白与换行）。"""
    return (CONTRACT_DIR / name).read_bytes()


def load_sample(name):
    """把黄金样本解析为 Python 对象。"""
    return json.loads(load_sample_bytes(name).decode("utf-8"))


def drive_single_bar(go_side, worker_side, payload, strategy):
    """发一帧样本后关闭写端，驱动 run() 跑到 EOF/出错，返回 (exit_code, 原始响应帧)。"""
    go_side.sendall(encode_frame(payload))
    go_side.shutdown(socket.SHUT_WR)
    exit_code = run(worker_side, strategy)
    raw_response = read_frame(go_side)
    assert raw_response is not None
    return exit_code, raw_response


def test_contract_full_bar_sample_decodes_to_identical_dict(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    payload = load_sample_bytes("bar_msg_full.json")
    expected_bar = load_sample("bar_msg_full.json")
    strategy = RecordingStrategy()

    # Act
    exit_code, raw_response = drive_single_bar(go_side, worker_side, payload, strategy)
    response = json.loads(raw_response.decode("utf-8"))

    # Assert：整体相等递归锁定每个键的解析
    # （seq/symbol/ts/o/h/l/c/v/account.cash/account.positions.各标的.qty/avg_cost）
    assert exit_code == 0
    assert strategy.received_bars == [expected_bar]
    assert response == {"seq": 1, "condition": "OK", "orderBatch": []}


def test_contract_empty_positions_sample_decodes_positions_as_empty_dict(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    payload = load_sample_bytes("bar_msg_empty_positions.json")
    expected_bar = load_sample("bar_msg_empty_positions.json")
    strategy = RecordingStrategy()

    # Act
    exit_code, _ = drive_single_bar(go_side, worker_side, payload, strategy)

    # Assert：空持仓必须解析为 {}（dict），不得为 None
    assert exit_code == 0
    assert strategy.received_bars == [expected_bar]
    positions = strategy.received_bars[0]["account"]["positions"]
    assert isinstance(positions, dict)
    assert positions == {}


def test_contract_order_response_matches_golden_sample(socket_pair):
    # Arrange：策略原样返回黄金样本的 orderBatch（含 limit_price 的订单字典）
    go_side, worker_side = socket_pair
    golden_response = load_sample("worker_response_order.json")
    strategy = RecordingStrategy(orders=golden_response["orderBatch"])
    payload = load_sample_bytes("bar_msg_full.json")  # seq=1 与上行样本对应

    # Act
    exit_code, raw_response = drive_single_bar(go_side, worker_side, payload, strategy)
    response = json.loads(raw_response.decode("utf-8"))

    # Assert：整体相等锁定 seq 回显、condition="ORDER" 与订单键集合
    assert exit_code == 0
    assert response == golden_response
    market_order, limit_order = response["orderBatch"]
    assert market_order["type"] == "MARKET"
    assert "limit_price" not in market_order  # MARKET 单不得有 limit_price 键
    assert limit_order["type"] == "LIMIT"
    assert "limit_price" in limit_order  # LIMIT 单必须有 limit_price 键


def test_contract_ok_response_matches_golden_sample(socket_pair):
    # Arrange：策略不下单；seq=2 的下行样本对应 OK 黄金样本
    go_side, worker_side = socket_pair
    strategy = RecordingStrategy(orders=[])
    payload = load_sample_bytes("bar_msg_empty_positions.json")

    # Act
    exit_code, raw_response = drive_single_bar(go_side, worker_side, payload, strategy)
    response = json.loads(raw_response.decode("utf-8"))

    # Assert
    assert exit_code == 0
    assert response == load_sample("worker_response_ok.json")


def test_contract_error_response_matches_golden_sample(socket_pair):
    # Arrange：黄金样本中没有 seq=3 的下行消息，以空持仓样本为底改 seq 构造
    go_side, worker_side = socket_pair
    bar = {**load_sample("bar_msg_empty_positions.json"), "seq": 3}
    payload = json.dumps(bar, separators=(",", ":")).encode("utf-8")
    strategy = RecordingStrategy(error=RuntimeError("strategy failed"))

    # Act
    exit_code, raw_response = drive_single_bar(go_side, worker_side, payload, strategy)
    response = json.loads(raw_response.decode("utf-8"))

    # Assert
    assert exit_code == 1
    assert response == load_sample("worker_response_error.json")


def test_contract_bar_timestamp_is_epoch_milliseconds_utc():
    # Arrange
    bar = load_sample("bar_msg_full.json")
    expected_epoch_ms = int(
        datetime(2024, 1, 2, 14, 30, tzinfo=timezone.utc).timestamp() * 1000
    )

    # Act / Assert：锁死 ts 为 epoch 毫秒（而非秒）
    assert bar["ts"] == 1_704_205_800_000
    assert bar["ts"] == expected_epoch_ms


def test_contract_run_accepts_manually_packed_big_endian_frame(socket_pair):
    # Arrange：不经 write_frame/encode_frame，手工拼 4 字节大端头 + 样本原始字节
    go_side, worker_side = socket_pair
    payload = load_sample_bytes("bar_msg_full.json")
    header = struct.pack("!I", len(payload))
    strategy = RecordingStrategy()

    # Act
    go_side.sendall(header + payload)
    go_side.shutdown(socket.SHUT_WR)
    exit_code = run(worker_side, strategy)
    raw_response = read_frame(go_side)

    # Assert
    assert exit_code == 0
    assert strategy.received_bars == [load_sample("bar_msg_full.json")]
    assert raw_response is not None
    assert json.loads(raw_response.decode("utf-8"))["seq"] == 1


def test_contract_max_frame_size_is_16_mib():
    # 与 test_harness_smoke.py 相同的锁定，放在本文件使契约自洽
    assert MAX_FRAME_SIZE == 16 << 20


@pytest.mark.parametrize(
    "bar_sample, response_sample",
    [
        pytest.param(
            "bar_msg_full.json", "worker_response_order.json", id="order-response"
        ),
        pytest.param(
            "bar_msg_empty_positions.json", "worker_response_ok.json", id="ok-response"
        ),
    ],
)
def test_contract_response_bytes_are_compact_json_matching_golden_sample(
    socket_pair, bar_sample, response_sample
):
    # Arrange：策略返回对应黄金样本的 orderBatch（OK 样本即为 []）
    go_side, worker_side = socket_pair
    golden_response = load_sample(response_sample)
    strategy = RecordingStrategy(orders=golden_response["orderBatch"])
    payload = load_sample_bytes(bar_sample)

    # Act：go 端读原始响应字节（read_frame 不解析）
    exit_code, raw_response = drive_single_bar(go_side, worker_side, payload, strategy)

    # Assert：线上字节必须是无空白紧凑 JSON，且解析后与黄金样本完全相等
    assert exit_code == 0
    assert b", " not in raw_response
    assert b": " not in raw_response
    assert json.loads(raw_response.decode("utf-8")) == golden_response
