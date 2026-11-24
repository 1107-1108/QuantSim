import json
import socket
import sys
import threading

import pytest

from communication import MAX_FRAME_SIZE, read_frame
from conftest import SOCKET_TEST_TIMEOUT_SECONDS, encode_frame
from main import main, run


class FakeStrategy:
    def __init__(self, orders=None, error=None):
        self.orders = [] if orders is None else orders
        self.error = error

    def on_bar(self, bar):
        if self.error is not None:
            raise self.error
        return self.orders


def send_json(go_side, message):
    payload = json.dumps(message, separators=(",", ":")).encode("utf-8")
    go_side.sendall(encode_frame(payload))


def read_response(go_side):
    payload = read_frame(go_side)
    assert payload is not None
    return json.loads(payload)


def test_run_returns_ok_response_and_zero_on_clean_disconnect(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=7))
    go_side.shutdown(socket.SHUT_WR)

    # Act
    exit_code = run(worker_side, FakeStrategy())
    response = read_response(go_side)

    # Assert
    assert exit_code == 0
    assert response == {"seq": 7, "condition": "OK", "orderBatch": []}


def test_run_echoes_orders_and_sequence_for_order_response(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    orders = [
        {"symbol": "AAPL", "side": "BUY", "type": "MARKET", "qty": 100},
        {"symbol": "MSFT", "side": "SELL", "type": "LIMIT", "qty": 25},
    ]
    send_json(go_side, make_bar(seq=42))
    go_side.shutdown(socket.SHUT_WR)

    # Act
    run(worker_side, FakeStrategy(orders=orders))
    response = read_response(go_side)

    # Assert
    assert response == {"seq": 42, "condition": "ORDER", "orderBatch": orders}


def test_run_processes_consecutive_bars_in_sequence_order(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=10))
    send_json(go_side, make_bar(seq=11))
    go_side.shutdown(socket.SHUT_WR)

    # Act
    exit_code = run(worker_side, FakeStrategy())
    responses = [read_response(go_side), read_response(go_side)]

    # Assert
    assert exit_code == 0
    assert responses == [
        {"seq": 10, "condition": "OK", "orderBatch": []},
        {"seq": 11, "condition": "OK", "orderBatch": []},
    ]


def test_run_returns_error_when_strategy_raises(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=7))
    strategy = FakeStrategy(error=RuntimeError("strategy failed"))

    # Act
    exit_code = run(worker_side, strategy)
    response = read_response(go_side)

    # Assert
    assert exit_code == 1
    assert response == {"seq": 7, "condition": "ERROR", "orderBatch": []}


def test_run_returns_error_when_strategy_returns_non_list(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=8))
    strategy = FakeStrategy(orders={"symbol": "AAPL"})

    # Act
    exit_code = run(worker_side, strategy)
    response = read_response(go_side)

    # Assert
    assert exit_code == 1
    assert response == {"seq": 8, "condition": "ERROR", "orderBatch": []}


def test_run_returns_error_when_order_is_not_a_dict(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=9))
    strategy = FakeStrategy(orders=[{"symbol": "AAPL"}, "not an order"])

    # Act
    exit_code = run(worker_side, strategy)
    response = read_response(go_side)

    # Assert
    assert exit_code == 1
    assert response == {"seq": 9, "condition": "ERROR", "orderBatch": []}


@pytest.mark.parametrize(
    "sequences",
    [pytest.param((1, 1), id="equal"), pytest.param((2, 1), id="decreasing")],
)
def test_run_rejects_non_increasing_sequence(socket_pair, make_bar, sequences):
    # Arrange
    go_side, worker_side = socket_pair
    first_seq, second_seq = sequences
    send_json(go_side, make_bar(seq=first_seq))
    send_json(go_side, make_bar(seq=second_seq))
    go_side.shutdown(socket.SHUT_WR)

    # Act
    exit_code = run(worker_side, FakeStrategy())
    first_response = read_response(go_side)
    second_response = read_response(go_side)

    # Assert
    assert exit_code == 1
    assert first_response == {
        "seq": first_seq,
        "condition": "OK",
        "orderBatch": [],
    }
    assert second_response == {
        "seq": second_seq,
        "condition": "ERROR",
        "orderBatch": [],
    }


def test_run_raises_value_error_when_seq_is_missing(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    bar = {key: value for key, value in make_bar().items() if key != "seq"}
    send_json(go_side, bar)
    go_side.shutdown(socket.SHUT_WR)

    # Act / Assert
    with pytest.raises(ValueError, match="invalid bar sequence"):
        run(worker_side, FakeStrategy())


@pytest.mark.parametrize(
    "seq",
    [
        pytest.param(0, id="zero"),
        pytest.param(-1, id="negative"),
        pytest.param(True, id="boolean"),
        pytest.param(1.5, id="float"),
        pytest.param(1 << 64, id="uint64-overflow"),
    ],
)
def test_run_raises_value_error_for_structurally_invalid_seq(
    socket_pair, make_bar, seq
):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=seq))
    go_side.shutdown(socket.SHUT_WR)

    # Act / Assert
    with pytest.raises(ValueError, match="invalid bar sequence"):
        run(worker_side, FakeStrategy())


def test_run_raises_value_error_when_bar_is_json_array(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, [{"seq": 1, "symbol": "AAPL"}])
    go_side.shutdown(socket.SHUT_WR)

    # Act / Assert
    with pytest.raises(ValueError, match="bar must be a JSON object"):
        run(worker_side, FakeStrategy())


def test_run_returns_error_when_order_contains_nan(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=12))
    strategy = FakeStrategy(
        orders=[{"symbol": "AAPL", "side": "BUY", "qty": float("nan")}]
    )

    # Act
    exit_code = run(worker_side, strategy)
    response = read_response(go_side)

    # Assert
    assert exit_code == 1
    assert response == {"seq": 12, "condition": "ERROR", "orderBatch": []}


@pytest.mark.parametrize(
    "qty",
    [
        pytest.param(0, id="zero"),
        pytest.param(-5, id="negative"),
        pytest.param("100", id="non-numeric"),
    ],
)
def test_run_passes_through_order_qty_without_worker_side_validation(
    socket_pair, make_bar, qty
):
    # Arrange：worker 不校验订单字段，qty 原样透传；
    # 订单校验由 Go 侧负责（见 python-worker/README.md「qty: 0 会触发 Go 的订单校验」）
    go_side, worker_side = socket_pair
    orders = [{"symbol": "AAPL", "side": "BUY", "type": "MARKET", "qty": qty}]
    send_json(go_side, make_bar(seq=15))
    go_side.shutdown(socket.SHUT_WR)

    # Act
    exit_code = run(worker_side, FakeStrategy(orders=orders))
    response = read_response(go_side)

    # Assert
    assert exit_code == 0
    assert response == {"seq": 15, "condition": "ORDER", "orderBatch": orders}


def test_run_returns_error_when_response_exceeds_frame_limit(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=13))
    strategy = FakeStrategy(orders=[{"symbol": "AAPL", "note": "x" * MAX_FRAME_SIZE}])

    # Act
    exit_code = run(worker_side, strategy)
    response = read_response(go_side)

    # Assert
    assert exit_code == 1
    assert response == {"seq": 13, "condition": "ERROR", "orderBatch": []}


def test_run_encodes_response_with_compact_json_separators(socket_pair, make_bar):
    # Arrange
    go_side, worker_side = socket_pair
    send_json(go_side, make_bar(seq=14))
    go_side.shutdown(socket.SHUT_WR)

    # Act
    run(worker_side, FakeStrategy())
    raw_response = read_frame(go_side)

    # Assert
    assert raw_response is not None
    assert b", " not in raw_response
    assert b": " not in raw_response


def test_main_returns_one_when_socket_path_does_not_exist(tmp_path, monkeypatch):
    # Arrange
    monkeypatch.chdir(tmp_path)
    monkeypatch.setattr(sys, "argv", ["main.py", "--socket", "missing.sock"])

    # Act
    exit_code = main()

    # Assert
    assert exit_code == 1


def test_main_returns_zero_after_clean_server_disconnect(tmp_path, monkeypatch):
    # Arrange
    monkeypatch.chdir(tmp_path)
    socket_path = "worker.sock"
    listener = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    listener.bind(socket_path)
    listener.listen(1)
    accept_errors = []

    def accept_and_close():
        try:
            conn, _ = listener.accept()
            conn.close()
        except BaseException as error:  # surface server failures in the test thread
            accept_errors.append(error)

    server = threading.Thread(target=accept_and_close)
    monkeypatch.setattr(sys, "argv", ["main.py", "--socket", socket_path])

    # Act
    server.start()
    try:
        exit_code = main()
    finally:
        # 兜底清理：即使 main 未发起连接，也解除 accept 阻塞并限时等待线程退出
        listener.close()
        server.join(timeout=SOCKET_TEST_TIMEOUT_SECONDS)

    # Assert
    assert not server.is_alive(), "accept 线程未在超时内退出（main 可能未发起连接）"
    assert not accept_errors
    assert exit_code == 0
