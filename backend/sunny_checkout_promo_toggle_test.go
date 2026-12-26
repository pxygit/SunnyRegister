package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
)

func TestNormalizeCheckoutRequestNoPromoReusesCheckoutPool(t *testing.T) {
	_, checkout, promotion, err := normalizeCheckoutRequest(sunnyCheckoutRequest{
		Plan:            "plus",
		LinkType:        "momo",
		UsePromo:        false,
		CheckoutProxies: "http://vn-checkout.example:8080",
	})
	if err != nil {
		t.Fatalf("no-promo request should not require Promotion pool: %v", err)
	}
	if len(checkout) != 1 || len(promotion) != 1 || checkout[0] != promotion[0] {
		t.Fatalf("checkout=%#v promotion=%#v", checkout, promotion)
	}
}

func TestCheckoutSinglePoolIsSharedInBothDirections(t *testing.T) {
	const pool = "first.example:8080\nsecond.example:8080\nfirst.example:8080"
	for _, in := range []sunnyCheckoutRequest{
		{Plan: "plus", LinkType: "momo", UsePromo: true, CheckoutProxies: pool, PromotionProxies: " \n"},
		{Plan: "plus", LinkType: "hosted", UsePromo: true, PromotionProxies: pool},
		{Plan: "plus", LinkType: "gcash", UsePromo: true, PromotionProxies: pool},
		{Plan: "pro", LinkType: "hosted", PromotionProxies: pool},
		{Plan: "team", LinkType: "hosted", PromotionProxies: pool},
	} {
		_, checkout, promotion, err := normalizeCheckoutRequest(in)
		if err != nil || len(checkout) != 2 || !slices.Equal(checkout, promotion) {
			t.Fatalf("%s/%s: checkout=%#v promotion=%#v err=%v", in.Plan, in.LinkType, checkout, promotion, err)
		}
	}
}

func TestCheckoutPrecheckOnlyRequestsTrialEligibility(t *testing.T) {
	for _, usePromo := range []bool{true, false} {
		t.Run(fmt.Sprint(usePromo), func(t *testing.T) {
			s := newSunnySessionTestServer(t)
			var requests atomic.Int32
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/probe-trial" {
					t.Errorf("unexpected diagnostic request %s", r.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body["proxy_url"] != "http://promotion.example:8080" {
					t.Errorf("wrong trial proxy %#v", body)
				}
				writeJSON(w, 200, map[string]any{"trial": map[string]any{"state": "eligible", "http": 200}, "traffic": map[string]any{"total_bytes": 0}})
			}))
			defer worker.Close()
			t.Setenv("PYTHON_WORKER_URL", worker.URL)
			previous := sunnyCheckoutEndpoint
			sunnyCheckoutEndpoint = worker.URL + "/unexpected-checkout"
			t.Cleanup(func() { sunnyCheckoutEndpoint = previous })
			var session SunnySession
			if err := s.db.First(&session).Error; err != nil {
				t.Fatal(err)
			}
			promotionProxy := ""
			if usePromo {
				promotionProxy = "http://promotion.example:8080"
			}
			body, _ := json.Marshal(map[string]any{"system_at": true, "session_ids": []uint{session.ID}, "promotion_proxies": promotionProxy, "use_promo": usePromo})
			rec := httptest.NewRecorder()
			s.sunnyCheckout(rec, httptest.NewRequest(http.MethodPost, "/api/sunny/checkout/precheck", bytes.NewReader(body)), []string{"precheck"})
			if rec.Code != 200 {
				t.Fatalf("precheck %d %s", rec.Code, rec.Body.String())
			}
			var result struct {
				Items []map[string]any `json:"items"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || len(result.Items) != 1 {
				t.Fatalf("invalid response %s", rec.Body.String())
			}
			item := result.Items[0]
			expected := "unknown"
			if usePromo {
				expected = "eligible"
			}
			if item["trial_eligibility"] != expected {
				t.Fatalf("wrong eligibility %#v", item)
			}
			for _, key := range []string{"checkout_kind", "checkout_error", "payment_methods"} {
				if _, ok := item[key]; ok {
					t.Fatalf("retired checkout diagnostic returned %s", key)
				}
			}
			want := int32(0)
			if usePromo {
				want = 1
			}
			if requests.Load() != want {
				t.Fatalf("unexpected upstream calls %d", requests.Load())
			}
		})
	}
}
