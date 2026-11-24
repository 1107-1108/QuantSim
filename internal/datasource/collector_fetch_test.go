package datasource

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

type yahooRequestRecord struct {
	symbol string
	query  url.Values
}

func installYahooTestServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	originalURL := yahoo_url
	originalClient := yahooHTTPClient
	yahoo_url = server.URL + "/"
	yahooHTTPClient = server.Client()
	t.Cleanup(func() {
		yahoo_url = originalURL
		yahooHTTPClient = originalClient
		server.Close()
	})
}

func writeYahooSymbolResponse(w http.ResponseWriter, symbol string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"chart":{"result":[{"meta":{"symbol":%q}}],"error":null}}`, symbol)
}

func TestYahooFetchFetchesSymbolsInOrderAndPassesQueryParameters(t *testing.T) {
	// Arrange
	var mutex sync.Mutex
	var requests []yahooRequestRecord
	installYahooTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		symbol := strings.TrimPrefix(r.URL.Path, "/")
		mutex.Lock()
		requests = append(requests, yahooRequestRecord{symbol: symbol, query: r.URL.Query()})
		mutex.Unlock()
		writeYahooSymbolResponse(w, symbol)
	})
	symbols := []string{"MSFT", "AAPL", "TSLA"}

	// Act
	responses, err := YahooFetch(symbols, "2024-01-02", "2024-01-10", "5m")

	// Assert
	if err != nil {
		t.Fatalf("YahooFetch returned an unexpected error: %v", err)
	}
	if len(responses) != len(symbols) {
		t.Fatalf("got %d responses, want %d", len(responses), len(symbols))
	}
	for index, symbol := range symbols {
		if got := responses[index].Chart.Result[0].Meta.Symbol; got != symbol {
			t.Errorf("response %d symbol = %q, want %q", index, got, symbol)
		}
	}
	mutex.Lock()
	gotRequests := append([]yahooRequestRecord(nil), requests...)
	mutex.Unlock()
	if len(gotRequests) != len(symbols) {
		t.Fatalf("got %d HTTP requests, want %d", len(gotRequests), len(symbols))
	}
	wantQuery := map[string]string{
		"period1":              "1704153600",
		"period2":              "1704844800",
		"interval":             "5m",
		"events":               "div,split",
		"includeAdjustedClose": "true",
	}
	for index, request := range gotRequests {
		if request.symbol != symbols[index] {
			t.Errorf("request %d symbol = %q, want %q", index, request.symbol, symbols[index])
		}
		for key, want := range wantQuery {
			if got := request.query.Get(key); got != want {
				t.Errorf("request %d query %s = %q, want %q", index, key, got, want)
			}
		}
	}
}

func TestYahooFetchStopsAtFirstRequestError(t *testing.T) {
	// Arrange
	var mutex sync.Mutex
	var requestedSymbols []string
	installYahooTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		symbol := strings.TrimPrefix(r.URL.Path, "/")
		mutex.Lock()
		requestedSymbols = append(requestedSymbols, symbol)
		mutex.Unlock()
		if symbol == "BAD" {
			http.Error(w, "upstream failure", http.StatusInternalServerError)
			return
		}
		writeYahooSymbolResponse(w, symbol)
	})

	// Act
	responses, err := YahooFetch([]string{"GOOD", "BAD", "NEVER"}, "2024-01-02", "2024-01-10", "1d")

	// Assert
	if err == nil {
		t.Fatal("expected the second symbol's HTTP error to be returned")
	}
	if responses != nil {
		t.Errorf("got responses %+v, want nil on error", responses)
	}
	if !strings.Contains(err.Error(), `fetch Yahoo data for "BAD"`) || !strings.Contains(err.Error(), "500") {
		t.Errorf("error = %q, want the failing symbol and HTTP status", err)
	}
	mutex.Lock()
	gotRequests := append([]string(nil), requestedSymbols...)
	mutex.Unlock()
	wantRequests := []string{"GOOD", "BAD"}
	if len(gotRequests) != len(wantRequests) {
		t.Fatalf("requested symbols = %v, want %v", gotRequests, wantRequests)
	}
	for index := range wantRequests {
		if gotRequests[index] != wantRequests[index] {
			t.Errorf("request %d = %q, want %q", index, gotRequests[index], wantRequests[index])
		}
	}
}
