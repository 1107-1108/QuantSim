package datasource

import (
	"math"
	"strings"
	"testing"
)

func TestBarAsTradedRejectsInvalidInputs(t *testing.T) {
	// Arrange
	cases := []struct {
		name        string
		bar         Bar
		splitFactor float64
		wantErrPart string
	}{
		{
			name:        "negative split factor",
			bar:         Bar{Open: 10, High: 12, Low: 9, Close: 11, PriceBasis: PriceSplitAdjusted},
			splitFactor: -2,
			wantErrPart: "invalid split factor",
		},
		{
			name:        "NaN split factor",
			bar:         Bar{Open: 10, High: 12, Low: 9, Close: 11, PriceBasis: PriceSplitAdjusted},
			splitFactor: math.NaN(),
			wantErrPart: "invalid split factor",
		},
		{
			name:        "infinite split factor",
			bar:         Bar{Open: 10, High: 12, Low: 9, Close: 11, PriceBasis: PriceSplitAdjusted},
			splitFactor: math.Inf(1),
			wantErrPart: "invalid split factor",
		},
		{
			name:        "zero adjusted price",
			bar:         Bar{Open: 0, High: 12, Low: 9, Close: 11, PriceBasis: PriceSplitAdjusted},
			splitFactor: 2,
			wantErrPart: "invalid as-traded price",
		},
		{
			name:        "negative adjusted price",
			bar:         Bar{Open: 10, High: -12, Low: 9, Close: 11, PriceBasis: PriceSplitAdjusted},
			splitFactor: 2,
			wantErrPart: "invalid as-traded price",
		},
		{
			name:        "NaN adjusted price",
			bar:         Bar{Open: 10, High: 12, Low: 9, Close: math.NaN(), PriceBasis: PriceSplitAdjusted},
			splitFactor: 2,
			wantErrPart: "invalid as-traded price",
		},
		{
			name:        "price overflows during restoration",
			bar:         Bar{Open: math.MaxFloat64, High: 12, Low: 9, Close: 11, PriceBasis: PriceSplitAdjusted},
			splitFactor: 2,
			wantErrPart: "invalid as-traded price",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// Act
			converted, err := testCase.bar.AsTraded(testCase.splitFactor)

			// Assert
			if err == nil || !strings.Contains(err.Error(), testCase.wantErrPart) {
				t.Fatalf("error = %v, want it to contain %q", err, testCase.wantErrPart)
			}
			if converted != (Bar{}) {
				t.Errorf("converted bar = %+v, want zero Bar on error", converted)
			}
		})
	}
}
