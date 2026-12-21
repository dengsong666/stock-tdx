package gotdx

import "github.com/bensema/gotdx/proto"

// HistoryAuctionHostAddresses 返回历史竞价回补用过的专用主站。
// 普通行情节点可能只返回空结果。每次返回独立列表，供调用方选择和轮换。
func HistoryAuctionHostAddresses() []string {
	return []string{"180.153.18.170:7709", "58.34.106.207:7709", "116.128.207.164:7709"}
}

// GetHistoryAuction 查询指定交易日的一页竞价过程快照。date 为八位年月日，
// 不允许用 0 查询当日。使用当前客户端配置的主站，count 为 0 时请求 500 条。
func (client *Client) GetHistoryAuction(date uint32, market uint8, code string, start, count uint32) (*proto.GetAuctionReply, error) {
	msg, err := proto.NewHistoryAuction(date, market, code, start, count)
	if err != nil {
		return nil, err
	}
	qc, err := client.quotationClient()
	if err != nil {
		return nil, err
	}
	return qc.execute(msg)
}

// StockHistoryAuction 保留主站返回的原始顺序、同秒记录和尾盘快照。
// 不自动翻页。Matched 是虚拟匹配量，不能替代 09:25 正式成交。
func (client *Client) StockHistoryAuction(date uint32, market uint8, code string, start, count uint32) ([]proto.AuctionData, error) {
	reply, err := client.GetHistoryAuction(date, market, code, start, count)
	if err != nil {
		return nil, err
	}
	return reply.List, nil
}
