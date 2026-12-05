// Package activebuy 提供按分钟聚合的主动买入、主动卖出净额查询服务。
//
// 数据来自 MAC 协议当日分笔（约 3 秒一条快照、带买卖方向）：把每条快照按分钟归桶，
// 主动买金额减主动卖金额即为该分钟的主动买入净额。分时协议本身只有价格、均价、量，
// 没有方向字段，因此不能用分时数据直接算净额。
package activebuy

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gotdx "github.com/bensema/gotdx"
	"github.com/bensema/gotdx/proto"
	"github.com/bensema/gotdx/types"
)

const (
	defaultTimeoutSec = 10
	// transactionsLimit 是单只股票单日分笔的拉取上限：3 秒快照一天约 4800 条，
	// 取整天才能翻到开盘那头（MAC 分笔从收盘往前分页，start=0 是收盘前最后一页）。
	transactionsLimit = uint32(50000)
	// sharesPerLot 是 A 股每手股数，用于把成交价（元）与成交量（手）换算成金额（元）。
	sharesPerLot = 100
)

// 方向编码。2026-12-05 用平安银行（000001）2026-12-04 的整天分笔校准：
// 价格上涨的快照 936 条编码 0、4 条编码 1；价格下跌的快照 934 条编码 1、6 条编码 0；
// 09:25 集合竞价与 15:00 收盘竞价编码 2；0/1/2 的成交量之和等于当日累计成交量，
// 编码 5（全天 22 条）不计入当日成交量，按非成交记录剔除。
const (
	actionBuy     = 0 // 主动买。
	actionSell    = 1 // 主动卖。
	actionNeutral = 2 // 中性（集合竞价、收盘竞价）。
)

// errUnsupportedCode 表示代码不是可识别的沪深北 A 股。
var errUnsupportedCode = fmt.Errorf("code 必须是沪深北 A 股六位代码")

// Point 是某一分钟的主动买卖汇总，金额单位为元、成交量单位为手。
type Point struct {
	Time       string  `json:"time"`        // 分钟标签，格式 HH:MM。
	BuyAmount  float64 `json:"buy_amount"`  // 主动买金额（元）。
	SellAmount float64 `json:"sell_amount"` // 主动卖金额（元）。
	NetAmount  float64 `json:"net_amount"`  // 主动买入净额（元），等于主动买减主动卖。
	BuyVol     int64   `json:"buy_vol"`     // 主动买量（手）。
	SellVol    int64   `json:"sell_vol"`    // 主动卖量（手）。
	NetVol     int64   `json:"net_vol"`     // 主动买净量（手）。
}

// Summary 是当天全部分钟的合计。
type Summary struct {
	BuyAmount  float64 `json:"buy_amount"`
	SellAmount float64 `json:"sell_amount"`
	NetAmount  float64 `json:"net_amount"`
	BuyVol     int64   `json:"buy_vol"`
	SellVol    int64   `json:"sell_vol"`
	NetVol     int64   `json:"net_vol"`
}

// Result 是一只股票某个交易日的分钟级主动买卖汇总与全天合计。
type Result struct {
	Code    string  `json:"code"`    // 六位证券代码。
	Date    string  `json:"date"`    // 交易日，格式 YYYYMMDD。
	Points  []Point `json:"points"`  // 按时间升序排列的分钟汇总。
	Summary Summary `json:"summary"` // 全天合计。
}

type macTransactionsClient interface {
	MACTransactionsWithDate(market uint8, code string, start uint32, count uint32, queryDate uint32) ([]proto.MACTransactionItem, error)
	Disconnect() error
}

type macClientFactory func(host string, timeoutSec int) macTransactionsClient

// Service 通过 MAC 分笔查询主动买卖，在多个 MAC 主站之间故障转移。
type Service struct {
	hosts      []string
	timeoutSec int
	newClient  macClientFactory

	mu        sync.Mutex
	preferred int
}

// NewService 创建使用内置 MAC 主站列表的生产服务。
func NewService() *Service {
	return newService(gotdx.MACHostAddresses(), defaultTimeoutSec, newMACClient)
}

// newService 创建可注入主站和客户端工厂的服务，便于离线测试。
func newService(hosts []string, timeoutSec int, factory macClientFactory) *Service {
	return &Service{hosts: append([]string(nil), hosts...), timeoutSec: timeoutSec, newClient: factory}
}

// newMACClient 创建只连接指定主站的 MAC 短连接客户端。
func newMACClient(host string, timeoutSec int) macTransactionsClient {
	return gotdx.NewMAC(
		gotdx.WithMacTCPAddress(host),
		gotdx.WithMacTCPAddressPool(),
		gotdx.WithTimeoutSec(timeoutSec),
	)
}

// Fetch 查询一只股票在 date（YYYYMMDD，传 0 表示最新交易日）当天的分钟级主动买卖汇总。
func (service *Service) Fetch(date uint32, code string) (Result, error) {
	market, cleanCode, err := resolveCode(code)
	if err != nil {
		return Result{}, err
	}
	items, err := service.transactions(market, cleanCode, date)
	if err != nil {
		return Result{}, err
	}
	return aggregate(cleanCode, date, items), nil
}

// transactions 拉取整天分笔；从当前优先主站开始，每个主站最多试一次。
func (service *Service) transactions(market uint8, code string, date uint32) ([]proto.MACTransactionItem, error) {
	if len(service.hosts) == 0 || service.newClient == nil {
		return nil, fmt.Errorf("没有配置 MAC 行情主站")
	}
	start := service.preferredHost()
	var lastErr error
	for attempt := 0; attempt < len(service.hosts); attempt++ {
		index := (start + attempt) % len(service.hosts)
		host := service.hosts[index]
		client := service.newClient(host, service.timeoutSec)
		items, err := client.MACTransactionsWithDate(market, code, 0, transactionsLimit, date)
		// 断开后的客户端会被永久标记为关闭，不能复用，每次尝试都新建。
		_ = client.Disconnect()
		if err == nil {
			service.setPreferredHost(index)
			return items, nil
		}
		lastErr = fmt.Errorf("host=%s: %w", host, err)
	}
	return nil, lastErr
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

// aggregate 把分笔快照按分钟归桶，剔除中性与非成交记录，输出升序分钟序列。
func aggregate(code string, date uint32, items []proto.MACTransactionItem) Result {
	type bucket struct {
		buyAmount  float64
		sellAmount float64
		buyVol     int64
		sellVol    int64
	}
	buckets := make(map[string]*bucket)
	var firstDatetime time.Time
	var totalBuyAmount, totalSellAmount float64
	var totalBuyVol, totalSellVol int64

	for _, item := range items {
		if firstDatetime.IsZero() && !item.Datetime.IsZero() {
			firstDatetime = item.Datetime
		}
		if item.BuyOrSell != actionBuy && item.BuyOrSell != actionSell {
			continue
		}
		key := item.Time
		if len(key) > 5 {
			key = key[:5]
		}
		current := buckets[key]
		if current == nil {
			current = &bucket{}
			buckets[key] = current
		}
		amount := float64(item.Vol) * item.Price * sharesPerLot
		if item.BuyOrSell == actionBuy {
			current.buyAmount += amount
			current.buyVol += int64(item.Vol)
			totalBuyAmount += amount
			totalBuyVol += int64(item.Vol)
		} else {
			current.sellAmount += amount
			current.sellVol += int64(item.Vol)
			totalSellAmount += amount
			totalSellVol += int64(item.Vol)
		}
	}

	keys := make([]string, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	points := make([]Point, 0, len(keys))
	for _, key := range keys {
		current := buckets[key]
		point := Point{
			Time:       key,
			BuyAmount:  math.Round(current.buyAmount),
			SellAmount: math.Round(current.sellAmount),
			BuyVol:     current.buyVol,
			SellVol:    current.sellVol,
		}
		point.NetAmount = point.BuyAmount - point.SellAmount
		point.NetVol = point.BuyVol - point.SellVol
		points = append(points, point)
	}

	summary := Summary{
		BuyAmount:  math.Round(totalBuyAmount),
		SellAmount: math.Round(totalSellAmount),
		BuyVol:     totalBuyVol,
		SellVol:    totalSellVol,
	}
	summary.NetAmount = summary.BuyAmount - summary.SellAmount
	summary.NetVol = summary.BuyVol - summary.SellVol

	return Result{
		Code:    code,
		Date:    resolveDate(date, firstDatetime),
		Points:  points,
		Summary: summary,
	}
}

// resolveDate 返回交易日文本：优先使用请求日期，其次取分笔自带的日期，最后回退到当前上海日期。
func resolveDate(date uint32, firstDatetime time.Time) string {
	if date != 0 {
		return strconv.FormatUint(uint64(date), 10)
	}
	if !firstDatetime.IsZero() {
		return firstDatetime.Format("20060102")
	}
	shanghai := time.FixedZone("Asia/Shanghai", 8*60*60)
	return time.Now().In(shanghai).Format("20060102")
}

// resolveCode 校验代码并推断 TDX 市场号，返回市场号与六位纯代码。
func resolveCode(code string) (uint8, string, error) {
	code = strings.TrimSpace(code)
	if !isSixDigits(code) {
		return 0, "", errUnsupportedCode
	}
	market, cleanCode, err := types.DecodeStockCode(code)
	if err != nil {
		// types.StockPrefix 只登记了 92 开头的北交所代码，4/8 开头的老代码按北交所兜底。
		if code[0] == '4' || code[0] == '8' {
			return types.MarketBJ.Uint8(), code, nil
		}
		return 0, "", errUnsupportedCode
	}
	switch market {
	case types.MarketSH, types.MarketSZ, types.MarketBJ:
		return market.Uint8(), cleanCode, nil
	default:
		return 0, "", errUnsupportedCode
	}
}

// isSixDigits 判断字符串是否为六位 ASCII 数字。
func isSixDigits(value string) bool {
	if len(value) != 6 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}
