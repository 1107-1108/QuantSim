import socket
import struct
import threading

import pytest

from communication import MAX_FRAME_SIZE, connect, read_frame, write_frame
from conftest import SOCKET_TEST_TIMEOUT_SECONDS, encode_frame


def test_write_then_read_round_trips_payload(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    payload = b'{"seq":1,"symbol":"AAPL"}'

    # Act
    write_frame(go_side, payload)
    received = read_frame(worker_side)

    # Assert
    assert received == payload


def test_read_frame_reads_consecutive_frames_in_order(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    first = b"first"
    second = b"second"
    go_side.sendall(encode_frame(first) + encode_frame(second))

    # Act
    received_first = read_frame(worker_side)
    received_second = read_frame(worker_side)

    # Assert
    assert (received_first, received_second) == (first, second)


def test_read_frame_returns_none_on_clean_disconnect(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    go_side.close()

    # Act
    result = read_frame(worker_side)

    # Assert
    assert result is None


def test_read_frame_rejects_zero_length_header(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    go_side.sendall(struct.pack("!I", 0))

    # Act / Assert
    with pytest.raises(ValueError, match="invalid frame length 0"):
        read_frame(worker_side)


def test_read_frame_rejects_length_above_maximum(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    go_side.sendall(struct.pack("!I", MAX_FRAME_SIZE + 1))
    go_side.shutdown(socket.SHUT_WR)

    # Act / Assert
    with pytest.raises(ValueError, match="invalid frame length"):
        read_frame(worker_side)


def test_read_frame_raises_eof_for_incomplete_header(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    go_side.sendall(b"\x00\x00")
    go_side.close()

    # Act / Assert
    with pytest.raises(EOFError, match="incomplete frame header"):
        read_frame(worker_side)


def test_read_frame_raises_eof_for_incomplete_payload(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    go_side.sendall(struct.pack("!I", 100) + b"x" * 50)
    go_side.close()

    # Act / Assert
    with pytest.raises(EOFError, match="incomplete frame payload"):
        read_frame(worker_side)


def test_maximum_size_payload_round_trips(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    payload = b"x" * MAX_FRAME_SIZE
    write_errors = []

    def write_payload():
        try:
            write_frame(go_side, payload)
        except BaseException as error:  # surface writer failures in the test thread
            write_errors.append(error)

    writer = threading.Thread(target=write_payload)

    # Act
    writer.start()
    received = read_frame(worker_side)
    writer.join(timeout=SOCKET_TEST_TIMEOUT_SECONDS)

    # Assert
    assert not writer.is_alive(), "16 MiB 写线程未在超时内完成（可能缓冲区塞满）"
    assert not write_errors
    assert received == payload


def test_write_frame_rejects_empty_payload(socket_pair):
    # Arrange
    go_side, _ = socket_pair

    # Act / Assert
    with pytest.raises(ValueError, match="invalid frame length 0"):
        write_frame(go_side, b"")


def test_write_frame_rejects_payload_above_maximum(socket_pair):
    # Arrange
    go_side, _ = socket_pair

    # Act / Assert
    with pytest.raises(ValueError, match="invalid frame length"):
        write_frame(go_side, b"x" * (MAX_FRAME_SIZE + 1))


def test_write_frame_uses_big_endian_length_prefix(socket_pair):
    # Arrange
    go_side, worker_side = socket_pair
    payload = b"abcde"

    # Act
    write_frame(go_side, payload)
    wire_bytes = worker_side.recv(4096)

    # Assert
    assert wire_bytes == struct.pack("!I", len(payload)) + payload


def test_connect_yields_connected_socket_and_closes_it(tmp_path, monkeypatch):
    # Arrange
    monkeypatch.chdir(tmp_path)
    socket_path = "worker.sock"
    listener = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    listener.bind(socket_path)
    listener.listen(1)

    # Act
    with connect(socket_path) as conn:
        peer = conn.getpeername()

    # Assert
    assert peer == socket_path
    with pytest.raises(OSError):
        conn.getpeername()

    listener.close()
