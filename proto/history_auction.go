package proto

import "fmt"

// NewHistoryAuction 复用 0x056a 的请求和响应。历史日期占请求体 [8:12]，
// 只在这个本地扩展中解释 Zero1，上游提供历史接口后可整体移除。
func NewHistoryAuction(date uint32, market uint8, code string, start, count uint32) (*GetAuction, error) {
	if _, err := parseYMD(date); err != nil {
		return nil, fmt.Errorf("历史竞价日期无效: %w", err)
	}
	if market > 2 {
		return nil, fmt.Errorf("历史竞价市场无效: %d", market)
	}
	if len(code) != 6 {
		return nil, fmt.Errorf("历史竞价代码须为六位数字: %q", code)
	}
	for i := range code {
		if code[i] < '0' || code[i] > '9' {
			return nil, fmt.Errorf("历史竞价代码须为六位数字: %q", code)
		}
	}
	return NewGetAuction(&GetAuctionRequest{
		Market: uint16(market), Code: [6]byte([]byte(code)),
		Zero1: date, Start: start, Count: count,
	}), nil
}
