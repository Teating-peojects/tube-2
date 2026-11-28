// Command loadtest is a read-path load test for the REDXTUBE API, the same browsing flow as loadtest/k6-read.js but
// with no external tool: each virtual user passes the age gate once, then browses the feed, trending, search and a
// video detail, and follows the signed stream (master, rendition playlist, first segment) when the API returns one.
// It prints percentiles per step and exits non-zero when a threshold of the k6 script is broken, so it can gate a
// release. Run it against an environment with realistic data: an empty database makes every query look fast.
//
//	go run ./cmd/loadtest -base http://localhost:8080 -origin http://localhost:3000 -vus 50 -duration 2m
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type sample struct {
	d      time.Duration
	status int
	err    bool
}

type stats struct {
	mu sync.Mutex
	m  map[string][]sample
}

func (s *stats) add(step string, d time.Duration, status int, err error) {
	s.mu.Lock()
	s.m[step] = append(s.m[step], sample{d, status, err != nil})
	s.mu.Unlock()
}

func pct(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	i := int(float64(len(ds)-1) * p)
	return ds[i]
}

func main() {
	base := flag.String("base", "http://localhost:8080", "API base URL")
	origin := flag.String("origin", "http://localhost:3000", "Origin header (a CORS-allowed web origin)")
	vus := flag.Int("vus", 50, "concurrent virtual users")
	dur := flag.Duration("duration", time.Minute, "how long each user keeps browsing")
	ramp := flag.Duration("ramp", 10*time.Second, "time over which users are started")
	think := flag.Duration("think", 0, "mean pause between iterations (the k6 script uses 1-3 s)")
	xff := flag.Bool("xff", false, "give each virtual user its own client IP through X-Forwarded-For (needs TRUST_PROXY_HEADERS=true on the API); without it every user shares one IP and hits the per-IP rate limits")
	flag.Parse()

	api := strings.TrimRight(*base, "/") + "/api/v1"
	st := &stats{m: map[string][]sample{}}
	start := time.Now()
	deadline := start.Add(*ramp + *dur)
	var wg sync.WaitGroup
	for i := 0; i < *vus; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			time.Sleep(*ramp / time.Duration(max(*vus, 1)) * time.Duration(i))
			jar, _ := cookiejar.New(nil)
			c := &http.Client{Jar: jar, Timeout: 20 * time.Second}
			do := func(step, method, url string, body []byte) (int, []byte) {
				t0 := time.Now()
				req, _ := http.NewRequest(method, url, bytes.NewReader(body))
				req.Header.Set("Origin", *origin)
				if *xff {
					req.Header.Set("X-Forwarded-For", fmt.Sprintf("10.%d.%d.%d", (i/65536)%256, (i/256)%256, i%256+1))
				}
				if body != nil {
					req.Header.Set("Content-Type", "application/json")
				}
				resp, err := c.Do(req)
				if err != nil {
					st.add(step, time.Since(t0), 0, err)
					return 0, nil
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				st.add(step, time.Since(t0), resp.StatusCode, nil)
				return resp.StatusCode, b
			}
			do("age gate", "POST", api+"/age/verify", []byte(`{"confirmed":true}`))
			for time.Now().Before(deadline) {
				var ids []string
				_, b := do("feed", "GET", api+"/videos", nil)
				var feed struct {
					Items []struct{ ID string } `json:"items"`
				}
				if json.Unmarshal(b, &feed) == nil {
					for _, it := range feed.Items {
						ids = append(ids, it.ID)
					}
				}
				do("trending", "GET", api+"/trending", nil)
				do("search", "GET", api+"/search?q=v", nil)
				if len(ids) > 0 {
					t0 := time.Now()
					code, b := do("detail", "GET", api+"/videos/"+ids[rand.IntN(len(ids))], nil)
					var d struct {
						StreamURL string `json:"streamUrl"`
					}
					if code == 200 && json.Unmarshal(b, &d) == nil && d.StreamURL != "" {
						if mc, mb := do("stream master", "GET", d.StreamURL, nil); mc == 200 {
							for _, l := range strings.Split(string(mb), "\n") {
								if strings.HasSuffix(l, ".m3u8") {
									pu := d.StreamURL[:strings.LastIndex(d.StreamURL, "/")+1] + l
									if pc, pb := do("stream rendition", "GET", pu, nil); pc == 200 {
										for _, s := range strings.Split(string(pb), "\n") {
											if strings.HasSuffix(s, ".ts") {
												do("stream segment", "GET", pu[:strings.LastIndex(pu, "/")+1]+s, nil)
												st.add("stream start", time.Since(t0), 200, nil)
												break
											}
										}
									}
									break
								}
							}
						}
					}
				}
				if *think > 0 {
					time.Sleep(*think/2 + time.Duration(rand.Int64N(int64(*think))))
				}
			}
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(start)

	limits := map[string]time.Duration{"feed": 300 * time.Millisecond, "detail": 400 * time.Millisecond, "search": 600 * time.Millisecond, "stream start": 1500 * time.Millisecond}
	steps := make([]string, 0, len(st.m))
	for k := range st.m {
		steps = append(steps, k)
	}
	sort.Strings(steps)
	var total, failed int
	broken := false
	fmt.Printf("%d virtual users, %s of load (%.0fs wall clock)\n\n%-16s %8s %9s %9s %9s %9s %7s\n", *vus, *dur, elapsed.Seconds(), "step", "requests", "p50", "p95", "p99", "max", "errors")
	for _, k := range steps {
		ss := st.m[k]
		ds := make([]time.Duration, 0, len(ss))
		bad := 0
		codes := map[int]int{}
		for _, s := range ss {
			ds = append(ds, s.d)
			codes[s.status]++
			if s.err || s.status >= 400 {
				bad++
			}
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		if k != "stream start" {
			total += len(ss)
			failed += bad
		}
		flagged := ""
		if lim, ok := limits[k]; ok && pct(ds, 0.95) > lim {
			flagged, broken = fmt.Sprintf("  <- p95 over %s", lim), true
		}
		fmt.Printf("%-16s %8d %9s %9s %9s %9s %7d%s\n", k, len(ss), pct(ds, .5).Round(100*time.Microsecond), pct(ds, .95).Round(100*time.Microsecond), pct(ds, .99).Round(100*time.Microsecond), ds[len(ds)-1].Round(100*time.Microsecond), bad, flagged)
		if bad > 0 {
			fmt.Printf("%-16s   status codes: %v\n", "", codes)
		}
	}
	rate := 0.0
	if total > 0 {
		rate = float64(failed) / float64(total)
	}
	fmt.Printf("\n%d requests, %.0f req/s, failed %.2f%%\n", total, float64(total)/elapsed.Seconds(), rate*100)
	if rate >= 0.01 {
		fmt.Println("THRESHOLD BROKEN: more than 1% of requests failed")
		broken = true
	}
	if broken {
		os.Exit(1)
	}
}
