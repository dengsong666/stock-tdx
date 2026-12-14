// Command minute_export 批量导出多只股票的 1 分钟 K 线，供模型侧研究使用（写入 gzip CSV，由
// `model/kline/minute_store.import_bars_csv` 切日分区入库）。
//
// 运行示例：
//
//	go run ./examples/minute_export -codes codes.json -out bars.csv.gz -period 5m -pages 30 -workers 32
//	go run ./examples/minute_export -all -out bars.csv.gz -period 1m -pages 6
//
// `codes.json` 形如 `[{"code":"000001","market":0}]`，`market` 0 = 深市、1 = 沪市。
// `-all` 改从服务端证券列表取沪深全部 A 股（不含北交所），与 `-codes` 二选一。
// 输出无表头，列序 `code,dt,open,high,low,close,vol,amount`，`dt` 为 `YYYYMMDDHHMM`；
// 已按 (code, 时间) 去重并按时间升序。分页从最新一根往回翻，`-pages 0` 表示翻到历史尽头或上限。
package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"sync"
	"time"

	gotdx "github.com/bensema/gotdx"
	"github.com/bensema/gotdx/proto"
	"github.com/bensema/gotdx/types"
)

// rangePageSize 是传统主行情服务端单次返回上限：请求更多也会被截断，短页则被当成历史尽头。
const rangePageSize = 699

// periods 映射命令行周期名到 TDX 协议类别；两个周期都用 times=1。
var periods = map[string]uint16{
	"1m": types.KLINE_TYPE_1MIN,
	"5m": types.KLINE_TYPE_5MIN,
}

type spec struct {
	Code   string `json:"code"`
	Market int    `json:"market"`
}

// allAShares 从服务端证券列表取沪深全部 A 股：深市 0 开头与 30 开头、沪市 6 开头（types.IsSZStock / IsSHStock），
// 不含北交所、指数、基金与债券。任一市场列表拉取失败即返回错误，不输出残缺清单。
func allAShares(timeoutSec int) ([]spec, error) {
	hosts := gotdx.MainHostAddresses()
	client := gotdx.New(gotdx.WithTCPAddress(hosts[0]), gotdx.WithTCPAddressPool(hosts[1:]...), gotdx.WithTimeoutSec(timeoutSec))
	defer client.Disconnect()
	var specs []spec
	for _, m := range []struct {
		market int
		suffix string
		match  func(string) bool
	}{{0, ".SZ", types.IsSZStock}, {1, ".SH", types.IsSHStock}} {
		list, err := client.StockAll(uint8(m.market))
		if err != nil {
			return nil, fmt.Errorf("拉取市场 %d 证券列表失败: %w", m.market, err)
		}
		for _, item := range list {
			if m.match(item.Code + m.suffix) {
				specs = append(specs, spec{Code: item.Code, Market: m.market})
			}
		}
	}
	return specs, nil
}

func fetchOne(client *gotdx.Client, s spec, category uint16, pages int) []proto.SecurityBar {
	var all []proto.SecurityBar
	for p := 0; p < pages; p++ {
		var bars []proto.SecurityBar
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			bars, err = client.StockKLine(category, uint8(s.Market), s.Code,
				uint16(p*rangePageSize), rangePageSize, 1, types.AdjustNone)
			if err == nil {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if err != nil {
			log.Printf("WARN %s page=%d err=%v", s.Code, p, err)
			break
		}
		if len(bars) == 0 {
			break
		}
		all = append(all, bars...)
		if len(bars) < rangePageSize {
			break
		}
	}
	return all
}

func main() {
	codesPath := flag.String("codes", "", "股票清单 JSON（[{code,market}]）")
	all := flag.Bool("all", false, "拉沪深全部 A 股（不含北交所），与 -codes 二选一")
	outPath := flag.String("out", "bars.csv.gz", "输出 gzip CSV 路径")
	periodName := flag.String("period", "1m", "K 线周期：1m 或 5m")
	workers := flag.Int("workers", 32, "并发连接数")
	pages := flag.Int("pages", 20, "单票最多翻页数（每页 699 根；0 表示翻到尽头，上限 40）")
	timeoutSec := flag.Int("timeout", 10, "单次请求超时秒数")
	flag.Parse()
	if (*codesPath == "") == !*all {
		log.Fatal("-codes 与 -all 必须且只能指定一个")
	}
	category, ok := periods[*periodName]
	if !ok {
		log.Fatalf("不支持的周期 %q，可选 1m / 5m", *periodName)
	}
	if *pages <= 0 || *pages > 40 {
		*pages = 40
	}

	var specs []spec
	if *all {
		var err error
		if specs, err = allAShares(*timeoutSec); err != nil {
			log.Fatal(err)
		}
	} else {
		raw, err := os.ReadFile(*codesPath)
		if err != nil {
			log.Fatal(err)
		}
		if err := json.Unmarshal(raw, &specs); err != nil {
			log.Fatal(err)
		}
	}
	if len(specs) == 0 {
		log.Fatal("股票清单为空")
	}

	out, err := os.Create(*outPath)
	if err != nil {
		log.Fatal(err)
	}
	defer out.Close()
	gz := gzip.NewWriter(out)
	bw := bufio.NewWriterSize(gz, 1<<20)

	type result struct {
		code string
		bars []proto.SecurityBar
	}
	jobs := make(chan spec, len(specs))
	for _, s := range specs {
		jobs <- s
	}
	close(jobs)
	results := make(chan result, *workers*2)

	var wg sync.WaitGroup
	for w := 0; w < *workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			primary, pool := gotdx.MainHostAddresses()[0], gotdx.MainHostAddresses()[1:]
			client := gotdx.New(gotdx.WithTCPAddress(primary), gotdx.WithTCPAddressPool(pool...),
				gotdx.WithTimeoutSec(*timeoutSec))
			defer client.Disconnect()
			for s := range jobs {
				results <- result{s.Code, fetchOne(client, s, category, *pages)}
			}
		}()
	}
	go func() { wg.Wait(); close(results) }()

	done, rows := 0, 0
	for r := range results {
		seen := make(map[string]struct{}, len(r.bars))
		sort.Slice(r.bars, func(i, j int) bool { return r.bars[i].DateTime.Before(r.bars[j].DateTime) })
		for _, b := range r.bars {
			dt := b.DateTime.Format("200601021504")
			if _, ok := seen[dt]; ok {
				continue
			}
			seen[dt] = struct{}{}
			fmt.Fprintf(bw, "%s,%s,%.3f,%.3f,%.3f,%.3f,%.0f,%.0f\n",
				r.code, dt, b.Open, b.High, b.Low, b.Close, b.Vol, b.Amount)
			rows++
		}
		done++
		if done%25 == 0 {
			log.Printf("进度 %d/%d 票，%d 行", done, len(specs), rows)
		}
	}
	if err := bw.Flush(); err != nil {
		log.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		log.Fatal(err)
	}
	log.Printf("完成 %d 票，%d 行（周期 %s）→ %s", done, rows, *periodName, *outPath)
}
