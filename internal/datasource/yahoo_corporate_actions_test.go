package datasource

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func assertCorporateActionsEqual(t *testing.T, got, want []CorporateAction) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d corporate actions, want %d: %+v", len(got), len(want), got)
	}
	for index := range want {
		if got[index].Symbol != want[index].Symbol {
			t.Errorf("action %d Symbol = %q, want %q", index, got[index].Symbol, want[index].Symbol)
		}
		if got[index].Type != want[index].Type {
			t.Errorf("action %d Type = %q, want %q", index, got[index].Type, want[index].Type)
		}
		_, gotOffset := got[index].Date.Zone()
		_, wantOffset := want[index].Date.Zone()
		if !got[index].Date.Equal(want[index].Date) || gotOffset != wantOffset {
			t.Errorf("action %d Date = %v, want %v", index, got[index].Date, want[index].Date)
		}
		if got[index].CashPerShare != want[index].CashPerShare {
			t.Errorf("action %d CashPerShare = %v, want %v", index, got[index].CashPerShare, want[index].CashPerShare)
		}
		if got[index].SplitRatio != want[index].SplitRatio {
			t.Errorf("action %d SplitRatio = %v, want %v", index, got[index].SplitRatio, want[index].SplitRatio)
		}
	}
}

func TestYahooResponse2CorporateActionsSortsAndConvertsEvents(t *testing.T) {
	// Arrange
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load exchange time zone: %v", err)
	}
	splitDate := time.Date(2024, time.January, 2, 9, 30, 0, 0, location)
	reverseSplitDate := time.Date(2024, time.January, 5, 9, 30, 0, 0, location)
	dividendDate := time.Date(2024, time.January, 10, 9, 30, 0, 0, location)
	payload := fmt.Sprintf(`{"chart":{"result":[{
		"meta":{"symbol":"AAPL","exchangeTimezoneName":"America/New_York","timezone":"EST","gmtoffset":-18000},
		"events":{
			"dividends":{"dividend":{"amount":0.24,"date":%d}},
			"splits":{
				"reverse":{"date":%d,"numerator":1,"denominator":10,"splitRatio":"1:10"},
				"split":{"date":%d,"numerator":4,"denominator":1,"splitRatio":"4:1"}
			}
		}
	}],"error":null}}`, dividendDate.Unix(), reverseSplitDate.Unix(), splitDate.Unix())
	response := decodeYahooResponse(t, payload)

	// Act
	actions, err := YahooResponse2CorporateActions(response)

	// Assert
	if err != nil {
		t.Fatalf("YahooResponse2CorporateActions returned an unexpected error: %v", err)
	}
	want := []CorporateAction{
		{Symbol: "AAPL", Type: ActionSplit, Date: splitDate, SplitRatio: 4},
		{Symbol: "AAPL", Type: ActionReverseSplit, Date: reverseSplitDate, SplitRatio: 0.1},
		{Symbol: "AAPL", Type: ActionDividend, Date: dividendDate, CashPerShare: 0.24},
	}
	assertCorporateActionsEqual(t, actions, want)
}

func TestYahooResponse2CorporateActionsHandlesEventBoundaries(t *testing.T) {
	// Arrange
	cases := []struct {
		name      string
		events    string
		want      []CorporateAction
		wantEmpty bool
	}{
		{name: "no events", wantEmpty: true},
		{
			name:   "dividends only",
			events: `"dividends":{"one":{"amount":1.25,"date":1704153600}}`,
			want: []CorporateAction{
				{Symbol: "AAPL", Type: ActionDividend, Date: time.Unix(1704153600, 0).UTC(), CashPerShare: 1.25},
			},
		},
		{
			name:   "splits only",
			events: `"splits":{"one":{"date":1704153600,"numerator":2,"denominator":1,"splitRatio":"2:1"}}`,
			want: []CorporateAction{
				{Symbol: "AAPL", Type: ActionSplit, Date: time.Unix(1704153600, 0).UTC(), SplitRatio: 2},
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// Arrange
			events := testCase.events
			if events != "" {
				events = `,"events":{` + events + `}`
			}
			response := decodeYahooResponse(t, fmt.Sprintf(
				`{"chart":{"result":[{"meta":{"symbol":"AAPL"}%s}],"error":null}}`, events))

			// Act
			actions, err := YahooResponse2CorporateActions(response)

			// Assert
			if err != nil {
				t.Fatalf("returned an unexpected error: %v", err)
			}
			if testCase.wantEmpty && len(actions) != 0 {
				t.Fatalf("got %+v, want no actions", actions)
			}
			assertCorporateActionsEqual(t, actions, testCase.want)
		})
	}
}

func TestYahooResponse2CorporateActionsRejectsInvalidResponses(t *testing.T) {
	// Arrange
	cases := []struct {
		name        string
		payload     string
		wantErrPart string
	}{
		{
			name:        "missing result",
			payload:     `{"chart":{"result":[],"error":null}}`,
			wantErrPart: "no result",
		},
		{
			name: "zero split denominator",
			payload: `{"chart":{"result":[{"meta":{"symbol":"AAPL"},"events":{
				"splits":{"bad":{"date":1704153600,"numerator":2,"denominator":0,"splitRatio":"2:0"}}
			}}],"error":null}}`,
			wantErrPart: "denominator 0",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// Arrange
			response := decodeYahooResponse(t, testCase.payload)

			// Act
			actions, err := YahooResponse2CorporateActions(response)

			// Assert
			if err == nil || !strings.Contains(err.Error(), testCase.wantErrPart) {
				t.Fatalf("error = %v, want it to contain %q", err, testCase.wantErrPart)
			}
			if actions != nil {
				t.Errorf("actions = %+v, want nil on error", actions)
			}
		})
	}
}

func TestYahooResponseCorporateActionsMatchesConversionFunction(t *testing.T) {
	// Arrange
	response := decodeYahooResponse(t, `{"chart":{"result":[{
		"meta":{"symbol":"MSFT","exchangeTimezoneName":"America/New_York"},
		"events":{"dividends":{"one":{"amount":0.75,"date":1704153600}}}
	}],"error":null}}`)
	want, wantErr := YahooResponse2CorporateActions(response)
	if wantErr != nil {
		t.Fatalf("set up conversion expectation: %v", wantErr)
	}

	// Act
	got, err := response.CorporateActions()

	// Assert
	if err != nil {
		t.Fatalf("CorporateActions returned an unexpected error: %v", err)
	}
	assertCorporateActionsEqual(t, got, want)
}

func TestYahooResponseCorporateActionsPropagatesConversionError(t *testing.T) {
	// Arrange
	var response YahooResponse

	// Act
	actions, err := response.CorporateActions()

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no result") {
		t.Fatalf("error = %v, want a missing-result error", err)
	}
	if actions != nil {
		t.Errorf("actions = %+v, want nil on error", actions)
	}
}
