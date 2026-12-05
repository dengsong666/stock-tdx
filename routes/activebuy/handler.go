package activebuy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// Path 是按分钟主动买入净额服务的固定地址。
	Path = "/api/stock/active-buy-net"
	// maxRequestBody 限制请求体大小：单只代码、可选日期，无需更大。
	maxRequestBody = 4 * 1024
)

// Fetcher 描述 Handler 需要的分钟级主动买卖查询能力。
type Fetcher interface {
	Fetch(date uint32, code string) (Result, error)
}

type activeBuyRequest struct {
	Code string `json:"code"`
	Date string `json:"date"`
}

type apiResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data"`
}

type handler struct {
	fetcher Fetcher
}

// Register 在 mux 上注册按分钟主动买入净额服务。
func Register(mux *http.ServeMux, fetcher Fetcher) {
	if mux == nil {
		return
	}
	mux.Handle(Path, NewHandler(fetcher))
}

// NewHandler 创建可独立测试的主动买入净额 HTTP Handler。
func NewHandler(fetcher Fetcher) http.Handler {
	return &handler{fetcher: fetcher}
}

// ServeHTTP 只接受 POST：校验代码与日期后查询单只股票，上游失败返回 502。
func (route *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "请求方法不允许")
		return
	}
	if route.fetcher == nil {
		writeError(w, http.StatusServiceUnavailable, "TDX 主动买入净额服务不可用")
		return
	}

	date, code, err := decodeRequest(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	result, err := route.fetcher.Fetch(date, code)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("TDX 主动买入净额请求失败: %v", err))
		return
	}
	if result.Points == nil {
		result.Points = []Point{}
	}
	writeJSON(w, http.StatusOK, apiResponse{Code: 0, Msg: "success", Data: result})
}

// decodeRequest 解码并校验代码与可选日期。
func decodeRequest(w http.ResponseWriter, r *http.Request) (uint32, string, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var request activeBuyRequest
	if err := decoder.Decode(&request); err != nil {
		return 0, "", fmt.Errorf("请求体格式错误: %w", err)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return 0, "", err
	}
	code := strings.TrimSpace(request.Code)
	if _, _, err := resolveCode(code); err != nil {
		return 0, "", err
	}
	date, err := parseDate(request.Date)
	if err != nil {
		return 0, "", err
	}
	return date, code, nil
}

// parseDate 把可选的 YYYYMMDD 文本转成协议日期整数，空值表示最新交易日。
func parseDate(value string) (uint32, error) {
	text := strings.TrimSpace(value)
	if text == "" {
		return 0, nil
	}
	if len(text) != 8 {
		return 0, fmt.Errorf("date 必须是 YYYYMMDD 格式的日期")
	}
	if _, err := time.Parse("20060102", text); err != nil {
		return 0, fmt.Errorf("date 必须是 YYYYMMDD 格式的日期")
	}
	number, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("date 必须是 YYYYMMDD 格式的日期")
	}
	return uint32(number), nil
}

// ensureJSONEOF 拒绝请求体里多出来的第二个 JSON 值。
func ensureJSONEOF(decoder *json.Decoder) error {
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("请求体只能包含一个 JSON 对象")
		}
		return fmt.Errorf("请求体格式错误: %w", err)
	}
	return nil
}

// writeError 按统一响应格式写错误。
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, apiResponse{Code: status, Msg: message, Data: nil})
}

// writeJSON 写 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, payload apiResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
