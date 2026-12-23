// Package quotes 提供面向业务调用的 TDX 批量股票行情服务。
package quotes

import (
	"fmt"
	"log"
	"math"
	"strings"
	"sync"

	gotdx "github.com/bensema/gotdx"
	"github.com/bensema/gotdx/proto"
)

const defaultTimeoutSec = 3

// quoteFieldBitmap 启用昨收、开高低收、成交量、成交额、更新时间、价格精度、涨跌停价、买卖一价量，
// 以及资金流字段：今日主力净额（位 0x38）与 DDX/DDY/DDZ（位 0x73~0x75）。
// DDX 与同花顺「dde大单净量」、主力净额与「dde大单净额」同口径（2026-12-02 实测相关 0.99），
// 但两家逐股大单判定不同：整体比值约 1.01，个别票差一倍且方向不定，不能与同花顺字段混用。
var quoteFieldBitmap = gotdx.MACFieldBitmap(
	gotdx.MACFieldPreClose, gotdx.MACFieldOpen, gotdx.MACFieldHigh, gotdx.MACFieldLow, gotdx.MACFieldClose,
	gotdx.MACFieldVol, gotdx.MACFieldAmount, gotdx.MACFieldServerUpdateDate, gotdx.MACFieldServerUpdateTime,
	gotdx.MACFieldDecimalPoint, gotdx.MACFieldBuyPriceLimit, gotdx.MACFieldSellPriceLimit,
	gotdx.MACFieldBidPrice, gotdx.MACFieldAskPrice, gotdx.MACFieldBidVolume, gotdx.MACFieldAskVolume,
	gotdx.MACFieldMainNetAmount, gotdx.MACFieldDDX, gotdx.MACFieldDDY, gotdx.MACFieldDDZ,
)

// StockQuote 是提供给内部业务服务的统一股票行情结构。
type StockQuote struct {
	Code           string  `json:"code"`
	Price          float64 `json:"price"`
	Change         float64 `json:"chg"`
	High           float64 `json:"high"`
	Low            float64 `json:"low"`
	Open           float64 `json:"open"`
	PreviousClose  float64 `json:"prev_close"`
	LimitUpPrice   float64 `json:"limit_up_price"`
	LimitDownPrice float64 `json:"limit_down_price"`
	BidPrice       float64 `json:"bid_price"`
	AskPrice       float64 `json:"ask_price"`
	BidVolume      uint32  `json:"bid_volume"`
	AskVolume      uint32  `json:"ask_volume"`
	BoardState     string  `json:"board_state"`
	Volume         float64 `json:"vol"`             // 今日成交量（手）
	Amount         float64 `json:"amount"`          // 今日成交额（元）
	MainNetAmount  float64 `json:"main_net_amount"` // 今日主力（大单）净额（元）
	DDX            float64 `json:"ddx"`             // 当日累计大单净量（占流通盘 %）
	DDY            float64 `json:"ddy"`             // 涨跌动因，口径待确认
	DDZ            float64 `json:"ddz"`             // 大单差分，口径待确认
	UpdatedAt      string  `json:"updated_at"`
}

// FetchResult 同时返回成功行情和 TDX 未返回的股票代码。
type FetchResult struct {
	Quotes       map[string]StockQuote
	MissingCodes []string
}

type macSymbolQuoteClient interface {
	MACSymbolQuotes(markets []uint8, codes []string, fieldBitmap [20]byte) (*proto.MACSymbolQuotesReply, error)
	Disconnect() error
}

type macClientFactory func(host string, timeoutSec int) macSymbolQuoteClient

// Service 通过独立短连接查询 TDX，并在多个 MAC 主站之间故障转移。
type Service struct {
	hosts      []string
	timeoutSec int
	newClient  macClientFactory

	mu        sync.Mutex
	preferred int
}

// NewService 创建使用内置 MAC 主站列表的生产行情服务。
func NewService() *Service {
	return newService(gotdx.MACHostAddresses(), defaultTimeoutSec, newMACClient)
}

// newService 创建可注入主站和客户端工厂的行情服务，便于离线测试。
func newService(hosts []string, timeoutSec int, factory macClientFactory) *Service {
	return &Service{
		hosts:      append([]string(nil), hosts...),
		timeoutSec: timeoutSec,
		newClient:  factory,
	}
}

// newMACClient 创建只连接指定主站的 TDX MAC 短连接客户端。
func newMACClient(host string, timeoutSec int) macSymbolQuoteClient {
	return gotdx.NewMAC(
		gotdx.WithMacTCPAddress(host),
		gotdx.WithMacTCPAddressPool(),
		gotdx.WithTimeoutSec(timeoutSec),
	)
}

// Fetch 查询一批股票行情；上游成功但缺失的代码单独返回，供调用方继续降级。
func (service *Service) Fetch(codes []string) (FetchResult, error) {
	markets := make([]uint8, 0, len(codes))
	for _, code := range codes {
		market, err := marketForCode(code)
		if err != nil {
			return FetchResult{}, err
		}
		markets = append(markets, market)
	}

	reply, err := service.query(markets, codes)
	if err != nil {
		return FetchResult{}, err
	}

	quotes := make(map[string]StockQuote, len(codes))
	if reply != nil {
		for _, item := range reply.Stocks {
			code := strings.TrimSpace(item.Symbol)
			if code == "" {
				continue
			}
			quotes[code] = stockQuoteFromItem(code, item.Values)
		}
	}

	missing := make([]string, 0)
	for _, code := range codes {
		if _, ok := quotes[code]; !ok {
			missing = append(missing, code)
		}
	}
	return FetchResult{Quotes: quotes, MissingCodes: missing}, nil
}

// indexMarketCode 是指数市场文本到 TDX 市场号的映射。
var indexMarketCode = map[string]uint8{
	"sh": 1,
	"sz": 0,
	"bj": 2,
}

// FetchIndexes 查询一批指数行情；响应键由市场与代码拼成（如 sh000001），避免与同号股票撞名。
func (service *Service) FetchIndexes(indexes []IndexRequest) (FetchResult, error) {
	markets := make([]uint8, 0, len(indexes))
	codes := make([]string, 0, len(indexes))
	keyByCode := make(map[string]string, len(indexes))
	for _, item := range indexes {
		market, ok := indexMarketCode[item.Market]
		if !ok {
			return FetchResult{}, fmt.Errorf("无效指数市场: %s", item.Market)
		}
		if existing, ok := keyByCode[item.Code]; ok && existing != item.Market+item.Code {
			return FetchResult{}, fmt.Errorf("指数代码 %s 不能同时出现在多个市场", item.Code)
		}
		keyByCode[item.Code] = item.Market + item.Code
		markets = append(markets, market)
		codes = append(codes, item.Code)
	}
	if len(codes) == 0 {
		return FetchResult{Quotes: map[string]StockQuote{}, MissingCodes: []string{}}, nil
	}

	reply, err := service.query(markets, codes)
	if err != nil {
		return FetchResult{}, err
	}

	quotes := make(map[string]StockQuote, len(codes))
	if reply != nil {
		for _, item := range reply.Stocks {
			code := strings.TrimSpace(item.Symbol)
			if code == "" {
				continue
			}
			key, ok := keyByCode[code]
			if !ok {
				continue
			}
			quote := stockQuoteFromItem(code, item.Values)
			quote.Code = key
			quote.BoardState = "unlimited"
			quotes[key] = quote
		}
	}

	missing := make([]string, 0)
	for _, item := range indexes {
		key := item.Market + item.Code
		if _, ok := quotes[key]; !ok {
			missing = append(missing, key)
		}
	}
	return FetchResult{Quotes: quotes, MissingCodes: missing}, nil
}

// query 从上次成功主站开始尝试，每次失败都使用全新的短连接切换下一主站。
func (service *Service) query(markets []uint8, codes []string) (*proto.MACSymbolQuotesReply, error) {
	if len(service.hosts) == 0 || service.newClient == nil {
		return nil, fmt.Errorf("没有配置 MAC 行情主站")
	}

	preferred := service.preferredHost()
	var lastErr error
	for offset := range service.hosts {
		index := (preferred + offset) % len(service.hosts)
		host := service.hosts[index]
		client := service.newClient(host, service.timeoutSec)
		reply, err := queryBatches(client, markets, codes)
		_ = client.Disconnect()
		if err == nil {
			service.setPreferredHost(index)
			return reply, nil
		}
		lastErr = fmt.Errorf("host=%s: %w", host, err)
		log.Printf("TDX 批量行情主站失败 host=%s: %v", host, err)
	}

	return nil, lastErr
}

// queryBatches 复用同一主站连接。实测单次请求超过 80 个代码时成功响应只覆盖前 80 个。
func queryBatches(client macSymbolQuoteClient, markets []uint8, codes []string) (*proto.MACSymbolQuotesReply, error) {
	const batchSize = 80
	all := &proto.MACSymbolQuotesReply{Stocks: make([]proto.MACSymbolQuoteItem, 0, len(codes))}
	for start := 0; start < len(codes); start += batchSize {
		end := min(start+batchSize, len(codes))
		batch, err := client.MACSymbolQuotes(markets[start:end], codes[start:end], quoteFieldBitmap)
		if err != nil {
			return nil, err
		}
		if batch != nil {
			all.Stocks = append(all.Stocks, batch.Stocks...)
		}
	}
	return all, nil
}

// preferredHost 返回当前优先主站下标。
func (service *Service) preferredHost() int {
	service.mu.Lock()
	defer service.mu.Unlock()
	if len(service.hosts) == 0 {
		return 0
	}
	return service.preferred % len(service.hosts)
}

// setPreferredHost 记录最近一次成功的主站。
func (service *Service) setPreferredHost(index int) {
	service.mu.Lock()
	service.preferred = index
	service.mu.Unlock()
}

// marketForCode 根据六位证券代码识别深市、沪市或北交所市场号。
func marketForCode(code string) (uint8, error) {
	if len(code) != 6 || !isASCIIDigits(code) {
		return 0, fmt.Errorf("无效股票代码: %s", code)
	}
	if strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") || strings.HasPrefix(code, "92") {
		return 2, nil
	}
	if strings.HasPrefix(code, "5") || strings.HasPrefix(code, "6") || strings.HasPrefix(code, "9") {
		return 1, nil
	}
	if strings.HasPrefix(code, "0") || strings.HasPrefix(code, "1") || strings.HasPrefix(code, "2") || strings.HasPrefix(code, "3") {
		return 0, nil
	}
	return 0, fmt.Errorf("无法识别股票市场: %s", code)
}

// stockQuoteFromItem 将动态字段值转换成稳定的业务行情结构。
func stockQuoteFromItem(code string, values map[string]any) StockQuote {
	precision, precisionOK := numericValue(values["decimal_point"])
	decimalPoint := int(precision)
	if !precisionOK || decimalPoint < 0 || decimalPoint > 6 || precision != float64(decimalPoint) {
		decimalPoint = 2
		precisionOK = false
	}
	previousClose := roundTo(numberValue(values["pre_close"]), decimalPoint)
	price := roundTo(numberValue(values["close"]), decimalPoint)
	change := 0.0
	if previousClose > 0 {
		change = roundTo((price-previousClose)/previousClose*100, 2)
	}

	quote := StockQuote{
		Code:           code,
		Price:          price,
		Change:         change,
		High:           roundTo(numberValue(values["high"]), decimalPoint),
		Low:            roundTo(numberValue(values["low"]), decimalPoint),
		Open:           roundTo(numberValue(values["open"]), decimalPoint),
		PreviousClose:  previousClose,
		LimitUpPrice:   max(0, roundTo(numberValue(values["buy_price_limit"]), decimalPoint)),
		LimitDownPrice: max(0, roundTo(numberValue(values["sell_price_limit"]), decimalPoint)),
		BidPrice:       roundTo(numberValue(values["bid_price"]), decimalPoint),
		AskPrice:       roundTo(numberValue(values["ask_price"]), decimalPoint),
		BidVolume:      uint32Value(values["bid_volume"]),
		AskVolume:      uint32Value(values["ask_volume"]),
		BoardState:     "unknown",
		Volume:         numberValue(values["vol"]),
		Amount:         math.Round(numberValue(values["amount"])),
		MainNetAmount:  math.Round(numberValue(values["main_net_amount"])),
		DDX:            roundTo(numberValue(values["ddx"]), 4),
		DDY:            roundTo(numberValue(values["ddy"]), 4),
		DDZ:            roundTo(numberValue(values["ddz"]), 4),
		UpdatedAt:      formatUpdatedAt(uint32Value(values["server_update_date"]), uint32Value(values["server_update_time"])),
	}
	if precisionOK {
		quote.BoardState = quote.boardState(values)
	}
	return quote
}

// boardState 只判断本次盘口。缺失的对手盘字段不能当作明确返回的零挂单。
func (q StockQuote) boardState(values map[string]any) string {
	for _, key := range []string{"buy_price_limit", "sell_price_limit", "bid_price", "ask_price", "bid_volume", "ask_volume"} {
		value, ok := numericValue(values[key])
		if !ok || value < 0 || (strings.HasSuffix(key, "_volume") && (value > math.MaxUint32 || value != math.Trunc(value))) {
			return "unknown"
		}
	}
	if q.Price <= 0 || (q.BidVolume == 0 && q.AskVolume == 0) ||
		(q.BidPrice == 0) != (q.BidVolume == 0) || (q.AskPrice == 0) != (q.AskVolume == 0) {
		return "unknown"
	}
	if q.LimitUpPrice == 0 && q.LimitDownPrice == 0 {
		return "unlimited"
	}
	if q.LimitDownPrice <= 0 || q.LimitUpPrice <= q.LimitDownPrice ||
		q.Price < q.LimitDownPrice || q.Price > q.LimitUpPrice ||
		q.BidPrice > q.LimitUpPrice || (q.BidPrice > 0 && q.BidPrice < q.LimitDownPrice) ||
		q.AskPrice > q.LimitUpPrice || (q.AskPrice > 0 && q.AskPrice < q.LimitDownPrice) ||
		(q.AskPrice > 0 && q.BidPrice >= q.AskPrice) {
		return "unknown"
	}
	switch {
	case q.Price == q.LimitUpPrice && q.BidPrice == q.LimitUpPrice && q.BidVolume > 0 && q.AskVolume == 0:
		return "up"
	case q.Price == q.LimitDownPrice && q.AskPrice == q.LimitDownPrice && q.AskVolume > 0 && q.BidVolume == 0:
		return "down"
	default:
		return "open"
	}
}

// numberValue 将协议动态字段中的常见数值类型统一转换为 float64。
func numberValue(value any) float64 {
	number, _ := numericValue(value)
	return number
}

func numericValue(value any) (float64, bool) {
	var number float64
	switch typed := value.(type) {
	case float64:
		number = typed
	case float32:
		number = float64(typed)
	case int:
		number = float64(typed)
	case int32:
		number = float64(typed)
	case int64:
		number = float64(typed)
	case uint:
		number = float64(typed)
	case uint32:
		number = float64(typed)
	case uint64:
		number = float64(typed)
	default:
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

// uint32Value 将协议动态字段转换为更新时间使用的 uint32。
func uint32Value(value any) uint32 {
	number := numberValue(value)
	if number <= 0 || number > math.MaxUint32 {
		return 0
	}
	return uint32(number)
}

// roundTo 按指定小数位对协议浮点数进行规范化。
func roundTo(value float64, digits int) float64 {
	factor := math.Pow10(digits)
	return math.Round(value*factor) / factor
}

// formatUpdatedAt 将 TDX 日期和时间字段格式化为北京时间文本。
func formatUpdatedAt(date uint32, clock uint32) string {
	if date == 0 || clock == 0 {
		return ""
	}
	dateText := fmt.Sprintf("%08d", date)
	timeText := fmt.Sprintf("%06d", clock)
	return fmt.Sprintf(
		"%s-%s-%s %s:%s:%s",
		dateText[0:4], dateText[4:6], dateText[6:8],
		timeText[0:2], timeText[2:4], timeText[4:6],
	)
}

// isASCIIDigits 判断文本是否完全由 ASCII 数字组成。
func isASCIIDigits(value string) bool {
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return value != ""
}
