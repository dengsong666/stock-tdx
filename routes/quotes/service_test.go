package quotes

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/bensema/gotdx/proto"
)

func TestFetchSplitsAtEightyWithoutLosingTail(t *testing.T) {
	var codes []string
	for i := 1; i <= 160; i++ {
		codes = append(codes, fmt.Sprintf("%06d", i))
	}
	codes = append(codes, "600519")
	var sizes []int
	client := &fakeMACClient{}
	client.onQuery = func(markets []uint8, batch []string, _ [20]byte) {
		sizes = append(sizes, len(batch))
		if len(markets) != len(batch) || (batch[0] == "600519" && markets[0] != 1) {
			t.Fatalf("markets=%v batch=%v", markets, batch)
		}
		client.reply = &proto.MACSymbolQuotesReply{}
		for _, code := range batch {
			if code != "000080" {
				client.reply.Stocks = append(client.reply.Stocks, proto.MACSymbolQuoteItem{Symbol: code})
			}
		}
	}
	service := newService([]string{"host"}, 3, func(string, int) macSymbolQuoteClient { return client })
	got, err := service.Fetch(codes)
	if err != nil || !reflect.DeepEqual(sizes, []int{80, 80, 1}) || len(got.Quotes) != 160 || got.Quotes["600519"].Code != "600519" || !reflect.DeepEqual(got.MissingCodes, []string{"000080"}) {
		t.Fatalf("sizes=%v returned=%d missing=%v error=%v", sizes, len(got.Quotes), got.MissingCodes, err)
	}
}

type fakeMACClient struct {
	reply        *proto.MACSymbolQuotesReply
	err          error
	onQuery      func(markets []uint8, codes []string, bitmap [20]byte)
	disconnected *int
}

func TestStockQuoteBoardState(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		override   map[string]any
	}{
		{"涨停", "up", nil},
		{"跌停", "down", map[string]any{"close": 1.78, "bid_price": 0, "bid_volume": 0, "ask_price": 1.78, "ask_volume": 1}},
		{"最新价仍涨停但有卖单", "open", map[string]any{"bid_price": 2.17, "ask_price": 2.18, "ask_volume": 1}},
		{"成交价已开板", "open", map[string]any{"close": 2.17}},
		{"无涨跌停限制", "unlimited", map[string]any{"buy_price_limit": 0, "sell_price_limit": 0}},
		{"无挂单", "unknown", map[string]any{"bid_price": 0, "bid_volume": 0}},
		{"卖一量缺失", "unknown", map[string]any{"ask_volume": nil}},
		{"卖一价格式错误", "unknown", map[string]any{"ask_price": "0"}},
		{"卖一价量不符", "unknown", map[string]any{"ask_price": 2.18}},
		{"负数", "unknown", map[string]any{"ask_volume": -1}},
		{"跌停价缺失", "unknown", map[string]any{"sell_price_limit": nil}},
		{"精度缺失", "unknown", map[string]any{"decimal_point": nil}},
		{"成交价越界", "unknown", map[string]any{"close": 2.19}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]any{"decimal_point": uint32(2), "buy_price_limit": float32(2.18), "sell_price_limit": float32(1.78),
				"close": 2.18, "bid_price": float32(2.18), "bid_volume": uint32(295286), "ask_price": 0, "ask_volume": 0}
			for key, value := range tc.override {
				if value == nil {
					delete(values, key)
				} else {
					values[key] = value
				}
			}
			q := stockQuoteFromItem("002005", values)
			if q.BoardState != tc.want {
				t.Fatalf("want %s, got %+v", tc.want, q)
			}
			if tc.want == "up" && (q.BidVolume != 295286 || q.BidPrice != 2.18 || q.LimitDownPrice != 1.78) {
				t.Fatalf("unexpected fields: %+v", q)
			}
		})
	}
}

// MACSymbolQuotes 返回预设协议结果并记录查询参数。
func (client *fakeMACClient) MACSymbolQuotes(markets []uint8, codes []string, bitmap [20]byte) (*proto.MACSymbolQuotesReply, error) {
	if client.onQuery != nil {
		client.onQuery(markets, codes, bitmap)
	}
	return client.reply, client.err
}

// Disconnect 记录短连接已在每次尝试后关闭。
func (client *fakeMACClient) Disconnect() error {
	if client.disconnected != nil {
		(*client.disconnected)++
	}
	return nil
}

// TestServiceFetchAndHostFailover 验证市场识别、字段转换、主站切换和优先主站记忆。
func TestServiceFetchAndHostFailover(t *testing.T) {
	attempts := make([]string, 0)
	disconnected := 0
	reply := &proto.MACSymbolQuotesReply{Stocks: []proto.MACSymbolQuoteItem{
		{
			Symbol: "600519",
			Values: map[string]any{
				"pre_close":          float64(1292.01),
				"open":               float64(1305),
				"high":               float64(1309.21),
				"low":                float64(1286.2),
				"close":              float64(1297.41),
				"decimal_point":      uint32(2),
				"buy_price_limit":    float64(1421.21),
				"server_update_date": uint32(20260724),
				"server_update_time": uint32(153057),
				"vol":                uint32(27555),
				"amount":             float32(4071318784),
				"main_net_amount":    float32(447284224),
				"ddx":                float32(0.024165649),
				"ddy":                float32(6.422003),
				"ddz":                float32(0.7980006),
			},
		},
		{
			Symbol: "920799",
			Values: map[string]any{
				"pre_close":       float32(28.46),
				"open":            float32(27.8),
				"high":            float32(28.26),
				"low":             float32(27.03),
				"close":           float32(27.03),
				"decimal_point":   uint32(2),
				"buy_price_limit": float32(36.99),
			},
		},
	}}
	var gotMarkets []uint8
	var gotCodes []string
	var gotBitmap [20]byte
	factory := func(host string, _ int) macSymbolQuoteClient {
		attempts = append(attempts, host)
		client := &fakeMACClient{disconnected: &disconnected}
		if host == "host-1" {
			client.err = errors.New("timeout")
			return client
		}
		client.reply = reply
		client.onQuery = func(markets []uint8, codes []string, bitmap [20]byte) {
			gotMarkets = append([]uint8(nil), markets...)
			gotCodes = append([]string(nil), codes...)
			gotBitmap = bitmap
		}
		return client
	}
	service := newService([]string{"host-1", "host-2"}, 3, factory)

	result, err := service.Fetch([]string{"600519", "300750", "920799"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotMarkets, []uint8{1, 0, 2}) {
		t.Fatalf("unexpected markets: %#v", gotMarkets)
	}
	if !reflect.DeepEqual(gotCodes, []string{"600519", "300750", "920799"}) {
		t.Fatalf("unexpected codes: %#v", gotCodes)
	}
	if gotBitmap != ([20]byte{0xbf, 0, 0x1e, 0x83, 0x03, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0x38}) {
		t.Fatalf("unexpected bitmap: %x", gotBitmap)
	}
	quote := result.Quotes["600519"]
	if quote.Price != 1297.41 || quote.Change != 0.42 || quote.LimitUpPrice != 1421.21 {
		t.Fatalf("unexpected quote: %#v", quote)
	}
	if quote.Volume != 27555 || quote.Amount != 4071318784 || quote.MainNetAmount != 447284224 {
		t.Fatalf("unexpected volume/amount/main net: %#v", quote)
	}
	if quote.DDX != 0.0242 || quote.DDY != 6.422 || quote.DDZ != 0.798 {
		t.Fatalf("unexpected ddx/ddy/ddz: %#v", quote)
	}
	if quote.UpdatedAt != "2026-07-24 15:30:57" {
		t.Fatalf("unexpected updated_at: %q", quote.UpdatedAt)
	}
	if !reflect.DeepEqual(result.MissingCodes, []string{"300750"}) {
		t.Fatalf("unexpected missing codes: %#v", result.MissingCodes)
	}
	if strings.Join(attempts, ",") != "host-1,host-2" || disconnected != 2 {
		t.Fatalf("unexpected attempts=%v disconnected=%d", attempts, disconnected)
	}

	if _, err := service.Fetch([]string{"600519"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(attempts, ",") != "host-1,host-2,host-2" {
		t.Fatalf("successful host should become preferred: %v", attempts)
	}
}

// TestServiceReturnsLastHostError 验证全部主站失败时返回最后一个带主站上下文的错误。
func TestServiceReturnsLastHostError(t *testing.T) {
	service := newService([]string{"host-1", "host-2"}, 3, func(host string, _ int) macSymbolQuoteClient {
		return &fakeMACClient{err: errors.New(host + " failed")}
	})
	_, err := service.Fetch([]string{"600519"})
	if err == nil || !strings.Contains(err.Error(), "host=host-2") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestMarketForCode 验证沪深北市场代码识别和非法输入拒绝。
func TestMarketForCode(t *testing.T) {
	tests := map[string]uint8{
		"600519": 1,
		"688001": 1,
		"000001": 0,
		"300750": 0,
		"920799": 2,
		"838275": 2,
	}
	for code, want := range tests {
		got, err := marketForCode(code)
		if err != nil || got != want {
			t.Fatalf("code=%s got=%d want=%d err=%v", code, got, want, err)
		}
	}
	if _, err := marketForCode("ABC"); err == nil {
		t.Fatal("expected invalid code error")
	}
}

// TestServiceFetchIndexes 验证指数市场号、响应键前缀与缺失回填。
func TestServiceFetchIndexes(t *testing.T) {
	var gotMarkets []uint8
	var gotCodes []string
	reply := &proto.MACSymbolQuotesReply{Stocks: []proto.MACSymbolQuoteItem{
		{
			Symbol: "000001",
			Values: map[string]any{
				"pre_close":       float64(3680.64),
				"close":           float64(3655.83),
				"decimal_point":   uint32(2),
				"buy_price_limit": float64(0),
			},
		},
		{
			Symbol: "399107",
			Values: map[string]any{
				"pre_close":     float64(2285.03),
				"close":         float64(2248.08),
				"decimal_point": uint32(2),
			},
		},
	}}
	service := newService([]string{"host-1"}, 3, func(_ string, _ int) macSymbolQuoteClient {
		return &fakeMACClient{
			reply: reply,
			onQuery: func(markets []uint8, codes []string, _ [20]byte) {
				gotMarkets = append([]uint8(nil), markets...)
				gotCodes = append([]string(nil), codes...)
			},
		}
	})

	result, err := service.FetchIndexes([]IndexRequest{
		{Market: "sh", Code: "000001"},
		{Market: "sz", Code: "399107"},
		{Market: "sh", Code: "000688"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotMarkets, []uint8{1, 0, 1}) {
		t.Fatalf("unexpected markets: %#v", gotMarkets)
	}
	if !reflect.DeepEqual(gotCodes, []string{"000001", "399107", "000688"}) {
		t.Fatalf("unexpected codes: %#v", gotCodes)
	}
	quote := result.Quotes["sh000001"]
	if quote.Price != 3655.83 || quote.Change != -0.67 || quote.Code != "sh000001" {
		t.Fatalf("unexpected index quote: %#v", quote)
	}
	if result.Quotes["sz399107"].Price != 2248.08 {
		t.Fatalf("unexpected index quote: %#v", result.Quotes["sz399107"])
	}
	if !reflect.DeepEqual(result.MissingCodes, []string{"sh000688"}) {
		t.Fatalf("unexpected missing indexes: %#v", result.MissingCodes)
	}
}

// TestServiceFetchIndexesRejectsMarketConflict 验证同号指数跨市场会被拒绝。
func TestServiceFetchIndexesRejectsMarketConflict(t *testing.T) {
	service := newService([]string{"host-1"}, 3, func(_ string, _ int) macSymbolQuoteClient {
		return &fakeMACClient{reply: &proto.MACSymbolQuotesReply{}}
	})
	_, err := service.FetchIndexes([]IndexRequest{
		{Market: "sh", Code: "000001"},
		{Market: "sz", Code: "000001"},
	})
	if err == nil || !strings.Contains(err.Error(), "多个市场") {
		t.Fatalf("unexpected error: %v", err)
	}
}
