package activebuy

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeFetcher struct {
	date   uint32
	code   string
	result Result
	err    error
}

func (fetcher *fakeFetcher) Fetch(date uint32, code string) (Result, error) {
	fetcher.date = date
	fetcher.code = code
	return fetcher.result, fetcher.err
}

func serveRequest(handler http.Handler, method, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, Path, bytes.NewBufferString(body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestHandlerSuccess(t *testing.T) {
	fetcher := &fakeFetcher{result: Result{
		Code: "000001",
		Date: "20261204",
		Points: []Point{
			{Time: "09:30", BuyAmount: 12004, SellAmount: 5005, NetAmount: 6999, BuyVol: 12, SellVol: 5, NetVol: 7},
		},
		Summary: Summary{BuyAmount: 12004, SellAmount: 5005, NetAmount: 6999, BuyVol: 12, SellVol: 5, NetVol: 7},
	}}

	recorder := serveRequest(NewHandler(fetcher), http.MethodPost, `{"code":" 000001 ","date":"20261204"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if fetcher.date != 20261204 || fetcher.code != "000001" {
		t.Fatalf("unexpected fetch args date=%d code=%q", fetcher.date, fetcher.code)
	}

	var payload struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Code    string           `json:"code"`
			Date    string           `json:"date"`
			Points  []map[string]any `json:"points"`
			Summary map[string]any   `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Code != 0 || payload.Msg != "success" || payload.Data.Code != "000001" || payload.Data.Date != "20261204" {
		t.Fatalf("unexpected payload %s", recorder.Body.String())
	}
	if len(payload.Data.Points) != 1 || payload.Data.Points[0]["net_amount"] != float64(6999) {
		t.Fatalf("unexpected points %s", recorder.Body.String())
	}
	if payload.Data.Summary["net_vol"] != float64(7) {
		t.Fatalf("unexpected summary %s", recorder.Body.String())
	}
}

func TestHandlerEmptyPointsUsesEmptyArray(t *testing.T) {
	recorder := serveRequest(NewHandler(&fakeFetcher{}), http.MethodPost, `{"code":"000001"}`)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"points":[]`) {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestHandlerRejectsBadRequests(t *testing.T) {
	cases := map[string]string{
		"bad json":       `{"code":`,
		"unknown field":  `{"code":"000001","granularity":"5m"}`,
		"missing code":   `{"date":"20261204"}`,
		"bad code":       `{"code":"00700"}`,
		"bad date":       `{"code":"000001","date":"20261332"}`,
		"short date":     `{"code":"000001","date":"202612"}`,
		"duplicate json": `{"code":"000001"} {"code":"600000"}`,
	}
	for name, body := range cases {
		recorder := serveRequest(NewHandler(&fakeFetcher{}), http.MethodPost, body)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d body=%s", name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestHandlerRejectsNonPost(t *testing.T) {
	recorder := serveRequest(NewHandler(&fakeFetcher{}), http.MethodGet, "")
	if recorder.Code != http.StatusMethodNotAllowed || recorder.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("status=%d allow=%q", recorder.Code, recorder.Header().Get("Allow"))
	}
}

func TestHandlerUpstreamError(t *testing.T) {
	recorder := serveRequest(NewHandler(&fakeFetcher{err: errors.New("all hosts failed")}), http.MethodPost, `{"code":"000001"}`)
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "all hosts failed") {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestHandlerWithoutFetcher(t *testing.T) {
	recorder := serveRequest(NewHandler(nil), http.MethodPost, `{"code":"000001"}`)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
