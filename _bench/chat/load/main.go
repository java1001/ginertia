// Chat load: -rooms rooms with -size members each; -rate messages/s in total, each sent by a member with POST.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

var (
	connected, received, failed, dropped, sent, sendErr atomic.Int64
	stopping                                            atomic.Bool
	mu                                                  sync.Mutex
	lats, acks                                          []int64
)

var tkey = []byte(`"t":`)

func record(b []byte, buf *[]int64) {
	i := bytes.Index(b, tkey)
	if i < 0 {
		return
	}
	b = b[i+4:]
	var n int64
	for _, c := range b {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int64(c-'0')
	}
	received.Add(1)
	*buf = append(*buf, time.Now().UnixNano()-n)
}

func main() {
	mode := flag.String("mode", "sse", "")
	rooms := flag.Int("rooms", 50, "")
	size := flag.Int("size", 20, "")
	rate := flag.Int("rate", 200, "")
	secs := flag.Int("secs", 10, "")
	base := flag.String("url", "http://127.0.0.1:9200", "")
	flag.Parse()
	n := *rooms * *size
	ctx, cancel := context.WithCancel(context.Background())
	cl := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 256, DisableCompression: true}}
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var buf []int64
			q := "?channel=room." + strconv.Itoa(i%*rooms)
			h := http.Header{"X-User": {"u" + strconv.Itoa(i)}}
			if *mode == "sse" {
				req, _ := http.NewRequestWithContext(ctx, "GET", *base+"/sse"+q, nil)
				req.Header = h
				res, err := cl.Do(req)
				if err != nil || res.StatusCode != 200 {
					failed.Add(1)
					return
				}
				defer res.Body.Close()
				connected.Add(1)
				br := bufio.NewReaderSize(res.Body, 4096)
				for {
					line, err := br.ReadSlice('\n')
					if err != nil {
						break
					}
					if len(line) > 6 && line[0] == 'd' {
						record(line, &buf)
					}
				}
			} else {
				c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(*base, "http")+"/ws"+q, &websocket.DialOptions{HTTPHeader: h})
				if err != nil {
					failed.Add(1)
					return
				}
				defer c.CloseNow()
				connected.Add(1)
				for {
					_, b, err := c.Read(ctx)
					if err != nil {
						break
					}
					record(b, &buf)
				}
			}
			if !stopping.Load() {
				dropped.Add(1)
			}
			mu.Lock()
			lats = append(lats, buf...)
			mu.Unlock()
		}(i)
		if i%50 == 49 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	for connected.Load()+failed.Load() < int64(n) {
		time.Sleep(20 * time.Millisecond)
	}
	fmt.Println("READY")
	time.Sleep(5 * time.Second)
	var ru0, ru1 syscall.Rusage
	syscall.Getrusage(0, &ru0)
	text := strings.Repeat("x", 100)
	total := *rate * *secs
	start := time.Now()
	var sw sync.WaitGroup
	for i := 0; i < total; i++ {
		at := start.Add(time.Duration(float64(i) / float64(*rate) * 1e9))
		if d := time.Until(at); d > 0 {
			time.Sleep(d)
		}
		sw.Add(1)
		go func(i int) {
			defer sw.Done()
			t0 := time.Now()
			body := fmt.Sprintf(`{"text":"%s","t":%d}`, text, t0.UnixNano())
			req, _ := http.NewRequest("POST", *base+"/rooms/"+strconv.Itoa(i%*rooms)+"/messages", strings.NewReader(body))
			req.Header.Set("X-User", "u"+strconv.Itoa(i%n))
			req.Header.Set("Content-Type", "application/json")
			res, err := cl.Do(req)
			if err != nil {
				sendErr.Add(1)
				return
			}
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if res.StatusCode != 204 {
				sendErr.Add(1)
				return
			}
			sent.Add(1)
			d := int64(time.Since(t0))
			mu.Lock()
			acks = append(acks, d)
			mu.Unlock()
		}(i)
	}
	sw.Wait()
	elapsed := time.Since(start).Seconds()
	syscall.Getrusage(0, &ru1)
	fmt.Println("SENT")
	time.Sleep(1500 * time.Millisecond)
	stopping.Store(true)
	cancel()
	wg.Wait()
	p := func(v []int64, q float64) float64 {
		if len(v) == 0 {
			return -1
		}
		return float64(v[int(float64(len(v)-1)*q)]) / 1e6
	}
	sort.Slice(lats, func(a, b int) bool { return lats[a] < lats[b] })
	sort.Slice(acks, func(a, b int) bool { return acks[a] < acks[b] })
	cpu := func(r syscall.Rusage) float64 {
		return float64(r.Utime.Sec+r.Stime.Sec) + float64(r.Utime.Usec+r.Stime.Usec)/1e6
	}
	out, _ := json.Marshal(map[string]any{"sent": sent.Load(), "send_err": sendErr.Load(), "expected": sent.Load() * int64(*size), "received": received.Load(),
		"conn_failed": failed.Load(), "dropped": dropped.Load(), "p50": p(lats, .5), "p95": p(lats, .95), "p99": p(lats, .99), "max": p(lats, 1), "ack_p50": p(acks, .5), "ack_p99": p(acks, .99),
		"client_cpu_pct": (cpu(ru1) - cpu(ru0)) / elapsed * 100, "elapsed": elapsed})
	fmt.Println(string(out))
}
