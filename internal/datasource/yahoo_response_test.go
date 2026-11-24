package datasource

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func completeYahooBarsResponse(t *testing.T) YahooResponse {
	t.Helper()
	return decodeYahooResponse(t, `{"chart":{"result":[{
		"meta":{"symbol":"AAPL"},
		"timestamp":[1704153600,1704240000],
		"indicators":{
			"quote":[{"open":[10,20],"high":[12,22],"low":[9,19],"close":[11,21],"volume":[100,200]}],
			"adjclose":[{"adjclose":[10.5,20.5]}]
		}
	}],"error":null}}`)
}

func TestYahooResponseBarsYieldsConvertedBarsInOrder(t *testing.T) {
	// Arrange
	response := completeYahooBarsResponse(t)

	// Act
	var got []Bar
	for bar, err := range response.Bars() {
		if err != nil {
			t.Fatalf("Bars yielded an unexpected error: %v", err)
		}
		got = append(got, bar)
	}

	// Assert
	want := []Bar{
		{Time: time.Unix(1704153600, 0).UTC(), Open: 10, High: 12, Low: 9, Close: 11, Volume: 100, AdjClose: 10.5, PriceBasis: PriceSplitAdjusted},
		{Time: time.Unix(1704240000, 0).UTC(), Open: 20, High: 22, Low: 19, Close: 21, Volume: 200, AdjClose: 20.5, PriceBasis: PriceSplitAdjusted},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("yielded bars = %+v, want %+v", got, want)
	}
}

func TestYahooResponseBarsYieldsConversionError(t *testing.T) {
	// Arrange
	response := decodeYahooResponse(t, `{"chart":{"result":[{
		"timestamp":[1704153600],"indicators":{"quote":[]}
	}],"error":null}}`)

	// Act
	var gotBars []Bar
	var gotErrors []error
	for bar, err := range response.Bars() {
		gotBars = append(gotBars, bar)
		gotErrors = append(gotErrors, err)
	}

	// Assert
	if len(gotBars) != 1 || len(gotErrors) != 1 {
		t.Fatalf("got %d bars and %d errors, want one of each", len(gotBars), len(gotErrors))
	}
	if gotBars[0] != (Bar{}) {
		t.Errorf("bar accompanying error = %+v, want zero Bar", gotBars[0])
	}
	if gotErrors[0] == nil || !strings.Contains(gotErrors[0].Error(), "no quote") {
		t.Errorf("error = %v, want a missing-quote conversion error", gotErrors[0])
	}
}

func TestYahooResponseBarsStopsWhenConsumerBreaks(t *testing.T) {
	// Arrange
	response := completeYahooBarsResponse(t)

	// Act
	yieldCount := 0
	for _, err := range response.Bars() {
		if err != nil {
			t.Fatalf("Bars yielded an unexpected error: %v", err)
		}
		yieldCount++
		break
	}

	// Assert
	if yieldCount != 1 {
		t.Errorf("consumer received %d bars after breaking, want 1", yieldCount)
	}
}

func TestYahooResponseSymbolsMapsMetadata(t *testing.T) {
	// Arrange
	cases := []struct {
		name    string
		payload string
		want    SymbolInfo
	}{
		{
			name: "equity with IANA exchange timezone",
			payload: `{"chart":{"result":[{"meta":{
				"symbol":"AAPL","longName":"Apple Inc.","exchangeName":"NMS","fullExchangeName":"NasdaqGS",
				"currency":"USD","instrumentType":"EQUITY","firstTradeDate":345479400,
				"exchangeTimezoneName":"America/New_York","timezone":"EST"
			}}],"error":null}}`,
			want: SymbolInfo{
				Symbol: "AAPL", Name: "Apple Inc.", Exchange: "NMS", Currency: "USD", AssetType: AssetStock,
				ListDate: time.Unix(345479400, 0).UTC(), DelistDate: nil, Timezone: "America/New_York",
				LotSize: -1, TickSize: -1, ISIN: "",
			},
		},
		{
			name: "unsupported asset type with timezone abbreviation fallback",
			payload: `{"chart":{"result":[{"meta":{
				"symbol":"XYZ","longName":"XYZ Fund","exchangeName":"NYQ","currency":"USD",
				"instrumentType":"MUTUALFUND","firstTradeDate":0,"timezone":"EST"
			}}],"error":null}}`,
			want: SymbolInfo{
				Symbol: "XYZ", Name: "XYZ Fund", Exchange: "NYQ", Currency: "USD", AssetType: "",
				ListDate: time.Unix(0, 0).UTC(), DelistDate: nil, Timezone: "EST",
				LotSize: -1, TickSize: -1, ISIN: "",
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// Arrange
			response := decodeYahooResponse(t, testCase.payload)

			// Act
			got, err := response.Symbols()

			// Assert
			if err != nil {
				t.Fatalf("Symbols returned an unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, testCase.want) {
				t.Errorf("SymbolInfo = %+v, want %+v", got, testCase.want)
			}
		})
	}
}

func TestValidateYahooResponseRejectsInvalidMarketData(t *testing.T) {
	// Arrange
	cases := []struct {
		name        string
		payload     string
		wantErrPart string
	}{
		{
			name:        "missing quote array",
			payload:     `{"chart":{"result":[{"timestamp":[1704153600],"indicators":{"quote":[]}}]}}`,
			wantErrPart: "no quote",
		},
		{
			name: "open length differs from timestamps",
			payload: `{"chart":{"result":[{"timestamp":[1704153600,1704240000],"indicators":{"quote":[{
				"open":[10],"high":[12,13],"low":[9,8],"close":[11,12],"volume":[100,200]
			}]}}]}}`,
			wantErrPart: "open length",
		},
		{
			name: "high length differs from timestamps",
			payload: `{"chart":{"result":[{"timestamp":[1704153600,1704240000],"indicators":{"quote":[{
				"open":[10,20],"high":[12],"low":[9,19],"close":[11,21],"volume":[100,200]
			}]}}]}}`,
			wantErrPart: "high length",
		},
		{
			name: "low length differs from timestamps",
			payload: `{"chart":{"result":[{"timestamp":[1704153600,1704240000],"indicators":{"quote":[{
				"open":[10,20],"high":[12,22],"low":[9],"close":[11,21],"volume":[100,200]
			}]}}]}}`,
			wantErrPart: "low length",
		},
		{
			name: "close length differs from timestamps",
			payload: `{"chart":{"result":[{"timestamp":[1704153600,1704240000],"indicators":{"quote":[{
				"open":[10,20],"high":[12,22],"low":[9,19],"close":[11],"volume":[100,200]
			}]}}]}}`,
			wantErrPart: "close length",
		},
		{
			name: "nonpositive open price",
			payload: `{"chart":{"result":[{"timestamp":[1704153600],"indicators":{"quote":[{
				"open":[0],"high":[12],"low":[9],"close":[11],"volume":[100]
			}]}}]}}`,
			wantErrPart: "nonpositive open",
		},
		{
			name: "missing high price",
			payload: `{"chart":{"result":[{"timestamp":[1704153600],"indicators":{"quote":[{
				"open":[10],"high":[null],"low":[9],"close":[11],"volume":[100]
			}]}}]}}`,
			wantErrPart: "missing or nonpositive high",
		},
		{
			name: "volume length differs from timestamps",
			payload: `{"chart":{"result":[{"timestamp":[1704153600],"indicators":{"quote":[{
				"open":[10],"high":[12],"low":[9],"close":[11],"volume":[100,200]
			}]}}]}}`,
			wantErrPart: "volume length",
		},
		{
			name: "missing volume",
			payload: `{"chart":{"result":[{"timestamp":[1704153600],"indicators":{"quote":[{
				"open":[10],"high":[12],"low":[9],"close":[11],"volume":[null]
			}]}}]}}`,
			wantErrPart: "missing or negative volume",
		},
		{
			name: "negative volume",
			payload: `{"chart":{"result":[{"timestamp":[1704153600],"indicators":{"quote":[{
				"open":[10],"high":[12],"low":[9],"close":[11],"volume":[-1]
			}]}}]}}`,
			wantErrPart: "missing or negative volume",
		},
		{
			name: "adjusted close length differs from timestamps",
			payload: `{"chart":{"result":[{"timestamp":[1704153600,1704240000],"indicators":{
				"quote":[{"open":[10,20],"high":[12,22],"low":[9,19],"close":[11,21],"volume":[100,200]}],
				"adjclose":[{"adjclose":[10.5]}]
			}}]}}`,
			wantErrPart: "adjclose length",
		},
		{
			name: "nonpositive adjusted close",
			payload: `{"chart":{"result":[{"timestamp":[1704153600],"indicators":{
				"quote":[{"open":[10],"high":[12],"low":[9],"close":[11],"volume":[100]}],
				"adjclose":[{"adjclose":[0]}]
			}}]}}`,
			wantErrPart: "invalid adjclose",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// Arrange
			response := decodeYahooResponse(t, testCase.payload)

			// Act
			err := ValidateYahooResponse(response)

			// Assert
			if err == nil || !strings.Contains(err.Error(), testCase.wantErrPart) {
				t.Fatalf("error = %v, want it to contain %q", err, testCase.wantErrPart)
			}
		})
	}
}

func TestYahooResponse2TradingDaysRejectsInvalidSession(t *testing.T) {
	// Arrange
	response := decodeYahooResponse(t, `{"chart":{"result":[{
		"meta":{"exchangeTimezoneName":"America/New_York","tradingPeriods":[[{"start":100,"end":100}]]}
	}],"error":null}}`)

	// Act
	days, err := YahooResponse2TradingDays(response)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "invalid Yahoo trading session") {
		t.Fatalf("error = %v, want an invalid-session error", err)
	}
	if days != nil {
		t.Errorf("days = %+v, want nil on error", days)
	}
}
