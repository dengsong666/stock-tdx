package activebuy

import (
	"errors"
	"testing"
	"time"

	"github.com/bensema/gotdx/proto"
)

type fakeClient struct {
	host         string
	items        []proto.MACTransactionItem
	err          error
	calls        int
	disconnected bool
}

func (client *fakeClient) MACTransactionsWithDate(_ uint8, _ string, start uint32, count uint32, _ uint32) ([]proto.MACTransactionItem, error) {
	client.calls++
	if client.disconnected {
		return nil, errors.New("client closed")
	}
	if start != 0 || count != transactionsLimit {
		return nil, errors.New("unexpected paging")
	}
	return client.items, client.err
}

func (client *fakeClient) Disconnect() error {
	client.disconnected = true
	return nil
}

// fakeFactory 按主站返回预设行为的新客户端，并记录每次新建的客户端。
type fakeFactory struct {
	errByHost map[string]error
	items     []proto.MACTransactionItem
	created   []*fakeClient
}

func (factory *fakeFactory) newClient(host string, _ int) macTransactionsClient {
	client := &fakeClient{host: host, items: factory.items, err: factory.errByHost[host]}
	factory.created = append(factory.created, client)
	return client
}

func macItem(timeText string, price float64, vol uint32, action uint16) proto.MACTransactionItem {
	return proto.MACTransactionItem{Time: timeText, Price: price, Vol: vol, BuyOrSell: action}
}

func TestAggregateByMinute(t *testing.T) {
	items := []proto.MACTransactionItem{
		macItem("09:25:00", 10, 100, actionNeutral),
		macItem("09:30:00", 10, 10, actionBuy),
		macItem("09:30:03", 10.01, 5, actionSell),
		macItem("09:30:06", 10.02, 2, actionBuy),
		macItem("09:30:09", 10.03, 50, 5),
		macItem("09:31:00", 10.10, 1, actionSell),
	}

	result := aggregate("000001", 20261204, items)

	if result.Code != "000001" || result.Date != "20261204" {
		t.Fatalf("unexpected identity %+v", result)
	}
	if len(result.Points) != 2 {
		t.Fatalf("expected 2 minute buckets, got %d: %+v", len(result.Points), result.Points)
	}

	first := result.Points[0]
	if first.Time != "09:30" {
		t.Fatalf("expected first bucket 09:30, got %+v", first)
	}
	if first.BuyAmount != 12004 || first.SellAmount != 5005 || first.NetAmount != 6999 {
		t.Fatalf("unexpected first amounts %+v", first)
	}
	if first.BuyVol != 12 || first.SellVol != 5 || first.NetVol != 7 {
		t.Fatalf("unexpected first volumes %+v", first)
	}

	second := result.Points[1]
	if second.Time != "09:31" || second.BuyAmount != 0 || second.SellAmount != 1010 || second.NetAmount != -1010 {
		t.Fatalf("unexpected second bucket %+v", second)
	}

	if result.Summary.BuyAmount != 12004 || result.Summary.SellAmount != 6015 || result.Summary.NetAmount != 5989 {
		t.Fatalf("unexpected summary %+v", result.Summary)
	}
	if result.Summary.BuyVol != 12 || result.Summary.SellVol != 6 || result.Summary.NetVol != 6 {
		t.Fatalf("unexpected summary volumes %+v", result.Summary)
	}
}

func TestAggregateResolvesDateFromItems(t *testing.T) {
	item := macItem("09:30:00", 10, 1, actionBuy)
	item.Datetime = time.Date(2026, 12, 4, 9, 30, 0, 0, time.Local)

	result := aggregate("600000", 0, []proto.MACTransactionItem{item})
	if result.Date != "20261204" {
		t.Fatalf("expected resolved date 20261204, got %q", result.Date)
	}
}

func TestAggregateEmptyResultKeepsEmptyPoints(t *testing.T) {
	result := aggregate("600000", 20261204, nil)
	if result.Points == nil || len(result.Points) != 0 {
		t.Fatalf("expected empty non-nil points, got %#v", result.Points)
	}
	if result.Summary != (Summary{}) {
		t.Fatalf("expected zero summary, got %+v", result.Summary)
	}
}

func TestFetchRejectsUnsupportedCode(t *testing.T) {
	service := newService([]string{"127.0.0.1:1"}, 1, (&fakeFactory{}).newClient)
	for _, code := range []string{"", "00700", "AAPL", "12345", "ABCDEF"} {
		if _, err := service.Fetch(0, code); err == nil {
			t.Fatalf("expected error for code %q", code)
		}
	}
}

func TestFetchFailsOverHosts(t *testing.T) {
	factory := &fakeFactory{
		errByHost: map[string]error{"bad:1": errors.New("dial failed")},
		items:     []proto.MACTransactionItem{macItem("09:30:00", 10, 10, actionBuy)},
	}
	service := newService([]string{"bad:1", "good:1"}, 1, factory.newClient)

	result, err := service.Fetch(20261204, " 000001 ")
	if err != nil {
		t.Fatalf("Fetch returned error: %v", err)
	}
	if result.Code != "000001" || len(result.Points) != 1 {
		t.Fatalf("unexpected result %+v", result)
	}
	if len(factory.created) != 2 {
		t.Fatalf("expected 2 client attempts, got %d", len(factory.created))
	}
	for _, client := range factory.created {
		if !client.disconnected {
			t.Fatalf("client for host %s was not disconnected", client.host)
		}
	}
	if service.preferredHost() != 1 {
		t.Fatalf("expected preferred host index 1, got %d", service.preferredHost())
	}
}

func TestFetchWithoutHostsReturnsError(t *testing.T) {
	service := newService(nil, 1, (&fakeFactory{}).newClient)
	if _, err := service.Fetch(0, "000001"); err == nil {
		t.Fatal("expected error when no hosts configured")
	}
}
