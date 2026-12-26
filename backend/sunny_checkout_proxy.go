package main

import (
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

type checkoutProxyResult struct {
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Country   string `json:"country,omitempty"`
}

func checkCheckoutProxyPool(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pool string `json:"pool"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	pool, err := splitCheckoutPool(body.Pool)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	client := sunnyCommerceHTTPClient(pool[rand.IntN(len(pool))])
	defer client.CloseIdleConnections()
	client.Timeout = 5 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	writeJSON(w, http.StatusOK, probeCheckoutProxy(r.Context(), client))
}

// Probe only fixed HTTPS destinations through the selected proxy. No account
// data goes to the probe services or proxy credentials back to the browser.
func probeCheckoutProxy(ctx context.Context, client *http.Client) checkoutProxyResult {
	var result checkoutProxyResult
	for _, endpoint := range []string{"https://www.cloudflare.com/cdn-cgi/trace", "https://ipinfo.io/country"} {
		if ctx.Err() != nil {
			break
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		result.OK = true
		result.LatencyMS = max(1, time.Since(start).Milliseconds())
		for _, line := range strings.Split(string(body), "\n") {
			if req.URL.Host == "www.cloudflare.com" && !strings.HasPrefix(line, "loc=") {
				continue
			}
			code := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "loc=")))
			if sunnyProxyCountryCodes[code] {
				result.Country = code
				return result
			}
		}
	}
	return result
}
