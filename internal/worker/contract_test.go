package worker

// 契约一致性测试（Go 侧）：以 contract/ 目录的黄金消息样本为单一事实来源，
// 锁定 Go 编码的线上格式。Python 侧对应测试为 python-worker/tests/test_contract.py。
// 变更纪律见 contract/README.md：改消息定义必须同步样本，否则本测试或 Python 侧变红。

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// readContractSample 读取 contract/ 目录下的黄金样本并解析为通用结构。
func readContractSample(t *testing.T, name string) map[string]interface{} {
	t.Helper()
	path := filepath.Join("..", "..", "contract", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取契约样本 %s: %v", name, err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("契约样本 %s 不是合法 JSON: %v", name, err)
	}
	return parsed
}

// marshalToMap 把线上消息编码为 JSON 后再解析为通用结构，与黄金样本同口径比较。
func marshalToMap(t *testing.T, msg interface{}) map[string]interface{} {
	t.Helper()
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("编码线上消息失败: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("线上消息编码结果不是合法 JSON: %v", err)
	}
	return parsed
}

func TestBarMsgWireFormatMatchesGoldenSamples(t *testing.T) {
	fullPositions := map[string]PositionSnapshot{
		"AAPL": {Qty: 100, AvgCost: 150.5},
		"MSFT": {Qty: 20.5, AvgCost: 300.125},
	}
	cases := []struct {
		name       string
		goldenFile string
		msg        BarMsg
	}{
		{
			name:       "含持仓的完整 bar 消息",
			goldenFile: "bar_msg_full.json",
			msg: BarMsg{
				Seq: 1, Symbol: "AAPL", Ts: 1704205800000,
				Open: 100.5, High: 101.5, Low: 99.5, Close: 101.0, Volume: 1234567.0,
				Account: AccountSnapshot{Cash: 250000.25, Positions: fullPositions},
			},
		},
		{
			name:       "空持仓必须编码为空对象",
			goldenFile: "bar_msg_empty_positions.json",
			msg: BarMsg{
				Seq: 2, Symbol: "MSFT", Ts: 1704205860000,
				Open: 300.0, High: 301.0, Low: 299.0, Close: 300.5, Volume: 500.0,
				Account: NewAccountSnapshot(999999.99),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			golden := readContractSample(t, tc.goldenFile)
			wire := marshalToMap(t, tc.msg)
			if !reflect.DeepEqual(wire, golden) {
				t.Fatalf("线上格式与黄金样本不一致\n线上: %#v\n样本: %#v", wire, golden)
			}
		})
	}
}

func TestWorkerResponseDecodesGoldenSamples(t *testing.T) {
	cases := []struct {
		name       string
		goldenFile string
		want       WorkerResponse
	}{
		{
			name:       "无订单响应",
			goldenFile: "worker_response_ok.json",
			want:       WorkerResponse{Seq: 2, Condition: "OK", OrderBatch: []OrderMsg{}},
		},
		{
			name:       "订单响应含市价与限价单",
			goldenFile: "worker_response_order.json",
			want: WorkerResponse{
				Seq: 1, Condition: "ORDER",
				OrderBatch: []OrderMsg{
					{Symbol: "AAPL", Side: "BUY", Type: "MARKET", Qty: 100},
					{Symbol: "MSFT", Side: "SELL", Type: "LIMIT", Qty: 20.5, LimitPrice: 305.5},
				},
			},
		},
		{
			name:       "策略错误响应",
			goldenFile: "worker_response_error.json",
			want:       WorkerResponse{Seq: 3, Condition: "ERROR", OrderBatch: []OrderMsg{}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join("..", "..", "contract", tc.goldenFile)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("读取契约样本 %s: %v", tc.goldenFile, err)
			}
			var response WorkerResponse
			if err := json.Unmarshal(data, &response); err != nil {
				t.Fatalf("黄金样本无法按 WorkerResponse 解码: %v", err)
			}
			if response.Seq != tc.want.Seq || response.Condition != tc.want.Condition {
				t.Fatalf("响应头不一致: got %+v, want %+v", response, tc.want)
			}
			if len(response.OrderBatch) != len(tc.want.OrderBatch) {
				t.Fatalf("订单数量不一致: got %d, want %d", len(response.OrderBatch), len(tc.want.OrderBatch))
			}
			for i, want := range tc.want.OrderBatch {
				if response.OrderBatch[i] != want {
					t.Fatalf("订单 %d 不一致: got %+v, want %+v", i, response.OrderBatch[i], want)
				}
			}
		})
	}
}

func TestGoldenTimestampIsEpochMilliseconds(t *testing.T) {
	golden := readContractSample(t, "bar_msg_full.json")
	ts, ok := golden["ts"].(float64)
	if !ok {
		t.Fatalf("黄金样本 ts 不是数字: %T", golden["ts"])
	}
	want := time.Date(2024, 1, 2, 14, 30, 0, 0, time.UTC).UnixMilli()
	if int64(ts) != want {
		t.Fatalf("ts 不是 epoch 毫秒口径: got %v, want %d", ts, want)
	}
}

func TestFrameConstantsMatchContract(t *testing.T) {
	// 与 Python 侧 communication.py 的 MAX_FRAME_SIZE / FRAME_HEADER 互为契约。
	if maxFrameSize != 16<<20 {
		t.Fatalf("帧上限漂移: got %d, want %d", maxFrameSize, 16<<20)
	}
	payload := []byte(`{"seq":1}`)
	frame, err := encodeFrame(payload)
	if err != nil {
		t.Fatalf("编码帧失败: %v", err)
	}
	if got := binary.BigEndian.Uint32(frame[:4]); got != uint32(len(payload)) {
		t.Fatalf("帧头不是 4 字节大端长度: got %d, want %d", got, len(payload))
	}
}

func TestOrderMsgOmitsZeroLimitPrice(t *testing.T) {
	// 市价单 LimitPrice 为零时不得出现在线上（omitempty 是契约的一部分）。
	order := OrderMsg{Symbol: "AAPL", Side: "BUY", Type: "MARKET", Qty: 100}
	wire := marshalToMap(t, order)
	if _, exists := wire["limit_price"]; exists {
		t.Fatalf("零值 limit_price 被编码上线: %v", wire)
	}
}
