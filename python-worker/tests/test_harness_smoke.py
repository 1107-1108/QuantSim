"""验证测试框架能导入被测模块，并锁定帧格式常量。"""

import communication


def test_frame_format_constants():
    assert communication.MAX_FRAME_SIZE == 16 << 20
    assert communication.FRAME_HEADER.size == 4
