package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type checkoutProbeTransport func(*http.Request) (*http.Response, error)

func (f checkoutProbeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckoutProbeMeasuresCountryThroughFixedServices(t *testing.T) {
	for _, test := range []struct {
		trace, fallback, want string
		calls                 int
	}{
		{"fl=test\nloc=PH\r\ncolo=MNL", "", "PH", 1},
		{"loc=XX", "eg\n", "EG", 2},
		{"loc=unknown", "XX", "", 2},
	} {
		calls := 0
		client := &http.Client{Transport: checkoutProbeTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.URL.Scheme != "https" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
				t.Fatal("diagnostic request must be anonymous over HTTPS")
			}
			body := test.trace
			if req.URL.Host == "ipinfo.io" {
				body = test.fallback
			} else if req.URL.Host != "www.cloudflare.com" {
				t.Fatal("unexpected destination")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		got := probeCheckoutProxy(context.Background(), client)
		if !got.OK || got.LatencyMS < 1 || got.Country != test.want || calls != test.calls {
			t.Fatalf("probe=%#v calls=%d", got, calls)
		}
	}
}

func TestCheckoutProbeUsesOnlyOneProxyAndNeverReturnsCredentials(t *testing.T) {
	var first, second atomic.Int32
	proxy := func(count *atomic.Int32) string {
		p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			count.Add(1)
			if r.Method != http.MethodConnect {
				t.Errorf("expected HTTPS tunnel, got %s", r.Method)
			}
			w.WriteHeader(http.StatusProxyAuthRequired)
		}))
		t.Cleanup(p.Close)
		return strings.Replace(p.URL, "://", "://test:secret@", 1)
	}
	for _, pool := range []string{proxy(&first) + "\n" + proxy(&second), "http://test:secret@invalid", ""} {
		body, _ := json.Marshal(map[string]string{"pool": pool})
		w := httptest.NewRecorder()
		new(Server).sunnyCheckout(w, httptest.NewRequest(http.MethodPost, "/api/sunny/checkout/proxy-check", strings.NewReader(string(body))), []string{"proxy-check"})
		if strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "127.0.0.1") {
			t.Fatal("leaked proxy details")
		}
		if strings.Contains(pool, "\n") {
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":false`) || (first.Load() > 0) == (second.Load() > 0) {
				t.Fatalf("expected one unavailable proxy, got %d %s", w.Code, w.Body.String())
			}
		} else if w.Code != 400 {
			t.Fatalf("invalid pool returned %d", w.Code)
		}
	}
}

func TestNormalizeCheckoutProxyUsesKookeeySocksProtocol(t *testing.T) {
	proxy, err := normalizeCheckoutProxy("gate.kookeey.info:1000:user:password-DE-session")
	if err != nil {
		t.Fatalf("normalize checkout proxy: %v", err)
	}
	if proxy != "socks5h://user:password-DE-session@gate.kookeey.info:1000" {
		t.Fatalf("proxy = %q", proxy)
	}
}

func TestNormalizeCheckoutProxyKeepsOrdinaryHTTPProtocol(t *testing.T) {
	proxy, err := normalizeCheckoutProxy("proxy.example.com:8080:user:password")
	if err != nil {
		t.Fatalf("normalize checkout proxy: %v", err)
	}
	if proxy != "http://user:password@proxy.example.com:8080" {
		t.Fatalf("proxy = %q", proxy)
	}
}
