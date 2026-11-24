package datasource

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

type stubRoundTripFunc func(*http.Request) (*http.Response, error)

func (function stubRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

func TestGetResponseWithClientRejectsMalformedRequestURL(t *testing.T) {
	// Arrange
	var response YahooResponse
	client := &http.Client{}

	// Act
	_, err := response.GetResponseWithClient(client, "://bad-url")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "create Yahoo request") {
		t.Fatalf("error = %v, want a request-construction error", err)
	}
}

func TestGetResponseWithClientSurfacesTransportError(t *testing.T) {
	// Arrange
	var response YahooResponse
	transportErr := errors.New("stub transport failure")
	client := &http.Client{Transport: stubRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, transportErr
	})}

	// Act
	_, err := response.GetResponseWithClient(client, "http://yahoo.test/v8/finance/chart/AAPL")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "request Yahoo data") || !strings.Contains(err.Error(), transportErr.Error()) {
		t.Fatalf("error = %v, want wrapped transport failure", err)
	}
}
