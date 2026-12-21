// 按指定交易日读取通达信竞价过程快照，标准输出可直接保存为 JSON 数组。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/bensema/gotdx"
	"github.com/bensema/gotdx/proto"
)

func main() {
	date := flag.Uint("date", 0, "交易日，必填，如 20261218")
	market := flag.Uint("market", 0, "市场，0 深圳、1 上海、2 北京")
	code := flag.String("code", "000572", "六位证券代码")
	host := flag.String("host", "", "仅使用指定主站，格式为 地址:端口")
	flag.Parse()
	if *date > 99999999 || *market > 2 {
		flag.Usage()
		os.Exit(2)
	}
	hosts := gotdx.HistoryAuctionHostAddresses()
	if *host != "" {
		hosts = []string{*host}
	}
	rows, err := fetch(hosts, uint32(*date), uint8(*market), *code)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(rows)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// 不让默认主站混入专用地址池。空响应可能与节点有关，依次尝试其余节点。
func fetch(hosts []string, date uint32, market uint8, code string) ([]proto.AuctionData, error) {
	var failures []error
	for _, host := range hosts {
		client := gotdx.New(gotdx.WithTCPAddress(host), gotdx.WithTCPAddressPool(),
			gotdx.WithPoolSize(1), gotdx.WithTimeoutSec(4))
		rows, err := client.StockHistoryAuction(date, market, code, 0, 500)
		client.Disconnect()
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", host, err))
			continue
		}
		if len(rows) == 0 {
			failures = append(failures, fmt.Errorf("%s: 未返回快照", host))
			continue
		}
		fmt.Fprintf(os.Stderr, "%s %08d %s 共 %d 条快照\n", host, date, code, len(rows))
		return rows, nil
	}
	return nil, errors.Join(failures...)
}
