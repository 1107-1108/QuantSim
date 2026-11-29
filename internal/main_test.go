package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"FinanceSimulator/datasource"
)

func TestCollectBacktestData(t *testing.T) {
	var aapl, msft datasource.YahooResponse
	inputs := []struct {
		response *datasource.YahooResponse
		payload  string
	}{
		{&aapl, `{"chart":{"result":[{
			"meta":{"symbol":"AAPL","exchangeTimezoneName":"America/New_York"},
			"timestamp":[1598621400,1598880600,1599053400],
			"indicators":{"quote":[{"open":[25,26,53],"high":[25,26,53],"low":[25,26,53],"close":[25,26,53],"volume":[100,100,100]}]},
			"events":{"splits":{"1598893200":{"date":1598893200,"numerator":4,"denominator":1},"1599053400":{"date":1599053400,"numerator":2,"denominator":1}}}
		}]}}`},
		{&msft, `{"chart":{"result":[{
			"meta":{"symbol":"MSFT"},
			"timestamp":[1598621400,1598880600],
			"indicators":{"quote":[{"open":[200,203],"high":[200,203],"low":[200,203],"close":[200,203],"volume":[100,100]}]}
		}]}}`},
	}
	for _, input := range inputs {
		if err := json.Unmarshal([]byte(input.payload), input.response); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2020, 8, 28, 0, 0, 0, 0, time.UTC)
	end := time.Date(2020, 9, 2, 0, 0, 0, 0, time.UTC)
	bars, splits, err := collectBacktestData([]datasource.YahooResponse{aapl, msft}, start, end)
	if err != nil {
		t.Fatal(err)
	}
	// 回测区间外的拆股参与价格还原，但不会作为账户事件交给引擎。
	if len(splits) != 1 || splits[0].Symbol != "AAPL" || splits[0].SplitRatio != 4 ||
		!splits[0].Date.Equal(time.Date(2020, 8, 31, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("unexpected replayed splits: %+v", splits)
	}
	if got := splits[0].Date.Location().String(); got != "America/New_York" {
		t.Errorf("split date location = %q, want America/New_York", got)
	}
	wantSymbols := []string{"AAPL", "MSFT", "AAPL", "MSFT"}
	wantCloses := []float64{200, 200, 52, 203}
	if len(bars) != len(wantSymbols) {
		t.Fatalf("got %d bars, want %d", len(bars), len(wantSymbols))
	}
	for i, item := range bars {
		if item.Symbol != wantSymbols[i] || item.Bar.Close != wantCloses[i] || item.Bar.PriceBasis != datasource.PriceAsTraded {
			t.Errorf("bar %d = %+v, want %s as-traded close %g", i, item, wantSymbols[i], wantCloses[i])
		}
	}
}

func mustYahooResponse(t *testing.T, payload string) datasource.YahooResponse {
	t.Helper()
	var response datasource.YahooResponse
	if err := json.Unmarshal([]byte(payload), &response); err != nil {
		t.Fatalf("unmarshal Yahoo fixture: %v", err)
	}
	return response
}

func TestCollectBacktestDataErrors(t *testing.T) {
	// Arrange
	start := time.Date(2020, 8, 28, 0, 0, 0, 0, time.UTC)
	end := time.Date(2020, 9, 2, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		payloads []string
		want     string
	}{
		{
			name:     "propagates Symbols errors",
			payloads: []string{`{}`},
			want:     "yahoo response has no result",
		},
		{
			name: "rejects a response without a symbol",
			payloads: []string{`{"chart":{"result":[{
				"meta":{"exchangeTimezoneName":"America/New_York"},
				"timestamp":[1598621400],
				"indicators":{"quote":[{"open":[10],"high":[10],"low":[10],"close":[10],"volume":[100]}]}
			}]}}`},
			want: "Yahoo 响应缺少标的代码",
		},
		{
			name: "wraps CorporateActions errors with the symbol",
			payloads: []string{`{"chart":{"result":[{
				"meta":{"symbol":"AAPL","exchangeTimezoneName":"America/New_York"},
				"timestamp":[1598621400],
				"indicators":{"quote":[{"open":[10],"high":[10],"low":[10],"close":[10],"volume":[100]}]},
				"events":{"splits":{"1598893200":{"date":1598893200,"numerator":4,"denominator":0}}}
			}]}}`},
			want: "AAPL: invalid Yahoo split data: AAPL has denominator 0",
		},
		{
			name: "wraps Bars errors with the symbol",
			payloads: []string{`{"chart":{"result":[{
				"meta":{"symbol":"AAPL","exchangeTimezoneName":"America/New_York"},
				"timestamp":[1598621400],
				"indicators":{"quote":[{"open":[10],"high":[10],"low":[10],"close":[null],"volume":[100]}]}
			}]}}`},
			want: "AAPL: convert Yahoo response to bars: missing or nonpositive close for Yahoo bar 0",
		},
		{
			name: "wraps as-traded conversion errors with the symbol and date",
			payloads: []string{`{"chart":{"result":[{
				"meta":{"symbol":"AAPL","exchangeTimezoneName":"America/New_York"},
				"timestamp":[1598621400],
				"indicators":{"quote":[{"open":[10],"high":[10],"low":[10],"close":[10],"volume":[100]}]},
				"events":{"splits":{"1598893200":{"date":1598893200,"numerator":1e308,"denominator":1e-308}}}
			}]}}`},
			want: "AAPL 2020-08-28: invalid split factor: +Inf",
		},
		{
			name: "rejects a symbol without bars in the backtest window",
			payloads: []string{`{"chart":{"result":[{
				"meta":{"symbol":"AAPL"},
				"timestamp":[1598457600],
				"indicators":{"quote":[{"open":[10],"high":[10],"low":[10],"close":[10],"volume":[100]}]}
			}]}}`},
			want: "AAPL 在指定回测区间没有行情",
		},
		{
			name: "rejects an empty response set",
			want: "没有可用于回测的行情",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			var responses []datasource.YahooResponse
			for _, payload := range test.payloads {
				responses = append(responses, mustYahooResponse(t, payload))
			}

			// Act
			bars, splits, err := collectBacktestData(responses, start, end)

			// Assert
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if bars != nil || splits != nil {
				t.Errorf("bars, splits = %+v, %+v, want nil, nil on error", bars, splits)
			}
		})
	}
}

func TestCollectBacktestDataTreatsReverseSplitsAsSplits(t *testing.T) {
	// Arrange
	response := mustYahooResponse(t, `{"chart":{"result":[{
		"meta":{"symbol":"AAPL","exchangeTimezoneName":"America/New_York"},
		"timestamp":[1598621400],
		"indicators":{"quote":[{"open":[80],"high":[80],"low":[80],"close":[80],"volume":[100]}]},
		"events":{"splits":{"1598893200":{"date":1598893200,"numerator":1,"denominator":2}}}
	}]}}`)
	start := time.Date(2020, 8, 28, 0, 0, 0, 0, time.UTC)
	end := time.Date(2020, 9, 2, 0, 0, 0, 0, time.UTC)

	// Act
	bars, splits, err := collectBacktestData([]datasource.YahooResponse{response}, start, end)

	// Assert
	if err != nil {
		t.Fatalf("collectBacktestData returned error: %v", err)
	}
	if len(bars) != 1 || bars[0].Bar.Close != 40 {
		t.Errorf("bars = %+v, want one reverse-split-restored close of 40", bars)
	}
	if len(splits) != 1 || splits[0].Type != datasource.ActionReverseSplit || splits[0].SplitRatio != 0.5 {
		t.Errorf("splits = %+v, want one 0.5 reverse split", splits)
	}
}

func TestCollectBacktestDataCollectsDividends(t *testing.T) {
	// Arrange
	response := mustYahooResponse(t, `{"chart":{"result":[{
		"meta":{"symbol":"AAPL","exchangeTimezoneName":"America/New_York"},
		"timestamp":[1598621400,1598880600],
		"indicators":{"quote":[{"open":[25,26],"high":[25,26],"low":[25,26],"close":[25,26],"volume":[100,100]}]},
		"events":{"dividends":{"1598893200":{"date":1598893200,"amount":0.82}}}
	}]}}`)
	start := time.Date(2020, 8, 28, 0, 0, 0, 0, time.UTC)
	end := time.Date(2020, 9, 2, 0, 0, 0, 0, time.UTC)

	// Act
	bars, actions, err := collectBacktestData([]datasource.YahooResponse{response}, start, end)

	// Assert
	if err != nil {
		t.Fatalf("collectBacktestData returned error: %v", err)
	}
	if len(actions) != 1 || actions[0].Type != datasource.ActionDividend || actions[0].Symbol != "AAPL" ||
		actions[0].CashPerShare != 0.82 {
		t.Errorf("actions = %+v, want one AAPL dividend of 0.82 per share", actions)
	}
	if !actions[0].Date.Equal(time.Date(2020, 8, 31, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("dividend date = %s, want 2020-08-31 midnight America/New_York", actions[0].Date)
	}
	// 分红不参与价格还原：收盘价保持原始口径。
	if len(bars) != 2 || bars[0].Bar.Close != 25 || bars[1].Bar.Close != 26 {
		t.Errorf("bars = %+v, want closes unchanged at 25 and 26", bars)
	}
}

func TestCollectBacktestDataIncludesStartAndExcludesEnd(t *testing.T) {
	// Arrange
	start := time.Date(2020, 8, 28, 0, 0, 0, 0, time.UTC)
	end := time.Date(2020, 9, 2, 0, 0, 0, 0, time.UTC)
	payload := fmt.Sprintf(`{"chart":{"result":[{
		"meta":{"symbol":"AAPL"},
		"timestamp":[%d,%d],
		"indicators":{"quote":[{"open":[10,20],"high":[10,20],"low":[10,20],"close":[10,20],"volume":[100,200]}]}
	}]}}`, start.Unix(), end.Unix())
	response := mustYahooResponse(t, payload)

	// Act
	bars, splits, err := collectBacktestData([]datasource.YahooResponse{response}, start, end)

	// Assert
	if err != nil {
		t.Fatalf("collectBacktestData returned error: %v", err)
	}
	if len(splits) != 0 {
		t.Errorf("splits = %+v, want none", splits)
	}
	if len(bars) != 1 || !bars[0].Bar.Time.Equal(start) || bars[0].Bar.Close != 10 {
		t.Errorf("bars = %+v, want only the bar at start with close 10", bars)
	}
}

func TestCollectBacktestDataPreservesRequestOrderForEqualTimestamps(t *testing.T) {
	// Arrange
	aapl := mustYahooResponse(t, `{"chart":{"result":[{
		"meta":{"symbol":"AAPL"},
		"timestamp":[1598621400],
		"indicators":{"quote":[{"open":[10],"high":[10],"low":[10],"close":[10],"volume":[100]}]}
	}]}}`)
	msft := mustYahooResponse(t, `{"chart":{"result":[{
		"meta":{"symbol":"MSFT"},
		"timestamp":[1598621400],
		"indicators":{"quote":[{"open":[20],"high":[20],"low":[20],"close":[20],"volume":[200]}]}
	}]}}`)
	start := time.Date(2020, 8, 28, 0, 0, 0, 0, time.UTC)
	end := time.Date(2020, 9, 2, 0, 0, 0, 0, time.UTC)

	// Act
	bars, splits, err := collectBacktestData([]datasource.YahooResponse{aapl, msft}, start, end)

	// Assert
	if err != nil {
		t.Fatalf("collectBacktestData returned error: %v", err)
	}
	if len(splits) != 0 {
		t.Errorf("splits = %+v, want none", splits)
	}
	if len(bars) != 2 || bars[0].Symbol != "AAPL" || bars[1].Symbol != "MSFT" {
		t.Errorf("bars = %+v, want equal-timestamp bars in request order AAPL, MSFT", bars)
	}
}
