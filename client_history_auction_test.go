package gotdx

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/bensema/gotdx/proto"
)

func TestHistoryAuctionWireAndRows(t *testing.T) {
	addr, stop := fakeMACServer(t, func(method uint16, p []byte) []byte {
		if method == proto.KMSG_CMD1 {
			return fakeHello1Body()
		}
		if method != proto.KMSG_AUCTION || len(p) != 28 {
			t.Errorf("unexpected method or payload: %x %x", method, p)
			return nil
		}
		le := binary.LittleEndian
		if le.Uint16(p) != 1 || string(p[2:8]) != "600877" || le.Uint32(p[12:]) != 3 || le.Uint32(p[16:]) != 0 {
			t.Errorf("市场、代码、模式或保留字段错误: %x", p)
		}
		switch le.Uint32(p[8:]) {
		case 20261218:
			if le.Uint32(p[20:]) != 0 || le.Uint32(p[24:]) != 500 {
				t.Errorf("默认分页参数错误: %x", p)
			}
		case 20261220:
			if le.Uint32(p[20:]) != 7 || le.Uint32(p[24:]) != 10 {
				t.Errorf("自定义分页参数错误: %x", p)
			}
			return []byte{0, 0}
		case 0: // 只有原来的当日查询能发零日期。
			return []byte{0, 0}
		default:
			t.Errorf("日期错位: %x", p)
		}
		body := make([]byte, 2+3*16)
		body[0] = 3
		for i, minute := range []uint16{564, 564, 899} {
			row := body[2+i*16:]
			le.PutUint16(row, minute)
			le.PutUint32(row[2:], math.Float32bits(12.5))
			le.PutUint32(row[6:], uint32(i+1))
			le.PutUint32(row[10:], ^uint32(8))
			row[15] = 57
		}
		return body
	})
	defer stop()
	c := New(WithTCPAddress(addr), WithTCPAddressPool(), WithPoolSize(1), WithTimeoutSec(2))
	defer c.Disconnect()
	rows, err := c.StockHistoryAuction(20261218, 1, "600877", 0, 0)
	if err != nil || len(rows) != 3 || rows[0].Time != "09:24:57" || rows[1].Time != rows[0].Time ||
		rows[0].Matched != 1 || rows[1].Matched != 2 || rows[2].Time != "14:59:57" ||
		rows[0].Price != 12.5 || rows[0].Unmatched != 9 || rows[0].Flag != -1 {
		t.Fatalf("历史快照异常: %+v %v", rows, err)
	}
	empty, err := c.GetHistoryAuction(20261220, 1, "600877", 7, 10)
	if err != nil || empty.Count != 0 || len(empty.List) != 0 {
		t.Fatalf("空响应不应回退到其他日期: %+v %v", empty, err)
	}
	if today, err := c.GetAuction(1, "600877", 0, 500); err != nil || today.Count != 0 {
		t.Fatalf("当日接口异常: %+v %v", today, err)
	}
}

func TestHistoryAuctionRejectsInvalidInputBeforeConnect(t *testing.T) {
	for _, tc := range []struct {
		date   uint32
		market uint8
		code   string
	}{
		{0, 0, "000572"}, {20260229, 1, "600877"}, {20261218, 3, "600877"},
		{20261218, 0, "572"}, {20261218, 0, "0005720"}, {20261218, 2, "92024x"},
	} {
		var c *Client // 校验失败时不应访问连接。
		if _, err := c.StockHistoryAuction(tc.date, tc.market, tc.code, 0, 500); err == nil {
			t.Errorf("未拒绝无效参数: %+v", tc)
		}
	}
}
