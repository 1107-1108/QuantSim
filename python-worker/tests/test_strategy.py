"""默认（示例）策略行为测试。

契约已裁定（2026-11-21 用户确认）：以当前实现为准——首个 AAPL 或 MSFT
bar 触发两笔订单（AAPL 100 股、MSFT 1000 股），全局 submitted 闩锁使
后续 bar 一律返回空。本文件锁定该契约；strategy.py 的 docstring 已同步修正。
"""

import pytest

from strategy import Strategy


EXPECTED_ORDERS = [
    {"symbol": "AAPL", "side": "BUY", "type": "MARKET", "qty": 100},
    {"symbol": "MSFT", "side": "BUY", "type": "MARKET", "qty": 1000},
]


@pytest.mark.parametrize("symbol", ["AAPL", "MSFT"])
def test_first_trigger_bar_returns_expected_orders(make_bar, symbol):
    # Arrange
    strategy = Strategy()

    # Act
    orders = strategy.on_bar(make_bar(symbol=symbol))

    # Assert
    assert orders == EXPECTED_ORDERS


def test_non_trigger_symbol_returns_no_orders(make_bar):
    # Arrange
    strategy = Strategy()

    # Act
    orders = strategy.on_bar(make_bar(symbol="TSLA"))

    # Assert
    assert orders == []


def test_submitted_latch_suppresses_all_later_orders(make_bar):
    # Arrange
    strategy = Strategy()
    strategy.on_bar(make_bar(seq=1, symbol="AAPL"))

    # Act
    later_orders = [
        strategy.on_bar(make_bar(seq=seq, symbol=symbol))
        for seq, symbol in enumerate(("MSFT", "AAPL", "TSLA"), start=2)
    ]

    # Assert
    assert later_orders == [[], [], []]


def test_orders_contain_exactly_the_required_fields(make_bar):
    # Arrange
    strategy = Strategy()

    # Act
    orders = strategy.on_bar(make_bar(symbol="AAPL"))

    # Assert
    assert [set(order) for order in orders] == [
        {"symbol", "side", "type", "qty"},
        {"symbol", "side", "type", "qty"},
    ]
