package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestTrialOfferMatrixAndSessionSelection(t *testing.T) {
	s := newSunnySessionTestServer(t)
	session := prepareSunnyTrialAccount(t, s)
	if err := s.db.Create(&SunnyProxy{Address: "http://vn-trial.example:8080", Country: "VN", PurposeTags: sunnyProxyPurposeCommerce, Status: "enabled", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	const half = "plus-3-months-50-pct-off"
	previous := sunnyCheckTrialOnly
	t.Cleanup(func() { sunnyCheckTrialOnly = previous })
	calls := map[string]int{}
	sunnyCheckTrialOnly = func(ctx context.Context, _ string) sunnyTrialProbeResult {
		offer := sunnyTrialOffer(ctx)
		proxy := text(ctx.Value(sunnyTrialProxyContextKey{}))
		calls[proxy+offer]++
		eligible := offer == half || (offer == sunnyFreeTeam && strings.Contains(proxy, "vn-trial")) || (offer == "plus-1-month-50-pct-off" && strings.Contains(proxy, "jp-trial"))
		if eligible {
			return sunnyTrialProbeResult{Eligibility: sunnyTrialEligible}
		}
		return sunnyTrialProbeResult{Eligibility: sunnyTrialIneligible}
	}
	check := func(offer, countries string, want int) {
		t.Helper()
		q := url.Values{"trial_offer": {offer}, "trial_countries": {countries}, "q": {session.Email}}
		page, err := s.sunnySessionList(q)
		if err != nil {
			t.Fatal(err)
		}
		items := page["items"].([]map[string]any)
		if len(items) != want || page["total"] != int64(want) {
			t.Fatalf("%v: got %d rows (total %v) want %d", q, len(items), page["total"], want)
		}
		if want > 0 && offer == half {
			offers := items[0]["trial_offer_results"].(trialOffers)
			if len(offers) != 5 || offers[sunnyFreeTeam]["JP"] != sunnyTrialIneligible || items[0]["trial_eligibility"] != sunnyTrialIneligible {
				t.Fatalf("unexpected projection: %v", offers)
			}
		}
		q.Set("selection", "all")
		all, err := s.sunnySessionList(q)
		if err != nil {
			t.Fatal(err)
		}
		ids := all["ids"].([]uint)
		if len(ids) != want || (want == 1 && ids[0] != session.ID) {
			t.Fatalf("%v selection: %v", q, ids)
		}
	}
	check("unknown", "", 1)
	check("none", "", 0)
	args := map[string]any{"session_ids": []uint{session.ID}, "countries": []string{"JP", "VN", "JP"}}
	for _, invalid := range [][]string{{}, {half, "other"}} {
		args["offers"] = invalid
		if _, err := s.createSunnyTrialTask(args); err == nil {
			t.Fatalf("accepted %v", invalid)
		}
	}
	args["offers"] = []string{sunnyFreePlus, "plus-1-month-50-pct-off", "plus-2-months-50-pct-off", half, sunnyFreeTeam, half}
	task, err := s.createSunnyTrialTask(args)
	if err != nil {
		t.Fatal(err)
	}
	s.executeSunnyTrialTask(&task, jsonMap(task.PayloadJSON))
	if len(calls) != 10 {
		t.Fatalf("expected ten combinations, got %v", calls)
	}
	for _, n := range calls {
		if n != 1 {
			t.Fatalf("duplicate probe: %v", calls)
		}
	}
	check(half, "JP,VN", 1)
	check(sunnyFreeTeam, "VN", 1)
	check(sunnyFreeTeam, "JP,VN", 0)
	check("plus-1-month-50-pct-off", "VN", 0)
	check(sunnyFreePlus, "", 0)
	check("none", "", 0)
	check("unknown", "", 0)
	check("all", "JP,VN", 1)
}

func TestTrialOfferHistoryAndPartialFailure(t *testing.T) {
	o := readTrialOffers(`{"jp":"ineligible"}`)
	if !o.matches("none", "", nil) || o.matches("unknown", "", nil) {
		t.Fatal(o)
	}
	o.put(sunnyFreeTeam, "VN", sunnyTrialEligible)
	if !o.matches("none", "", []string{"JP"}) || !o.matches("unknown", "", []string{"US"}) {
		t.Fatal(o)
	}
	previous := sunnyCheckTrialOnly
	t.Cleanup(func() { sunnyCheckTrialOnly = previous })
	sunnyCheckTrialOnly = func(ctx context.Context, _ string) sunnyTrialProbeResult {
		if sunnyTrialOffer(ctx) == sunnyFreeTeam {
			return sunnyTrialProbeResult{TrialError: "timeout"}
		}
		return sunnyTrialProbeResult{Eligibility: sunnyTrialEligible}
	}
	result := probeTrialOffers(context.Background(), sunnyTrialCandidate{}, nil, []string{"VN"}, []string{sunnyFreeTeam, sunnyFreePlus})
	o.merge(result.Offers)
	if !result.Retried || !strings.Contains(result.TrialError, "timeout") || o[sunnyFreeTeam]["VN"] != sunnyTrialEligible || o[sunnyFreePlus]["VN"] != sunnyTrialEligible || o[sunnyFreePlus]["JP"] != sunnyTrialIneligible {
		t.Fatalf("partial check: %+v history: %v", result, o)
	}
}

func TestTrialTeamFailurePreservesManualPlus(t *testing.T) {
	s := newSunnySessionTestServer(t)
	session := prepareSunnyTrialAccount(t, s)
	if err := s.db.Model(&SunnyAccount{}).Where("email = ?", session.Email).Update("trial_eligibility", sunnyTrialEligible).Error; err != nil {
		t.Fatal(err)
	}
	previous := sunnyCheckTrialOnly
	t.Cleanup(func() { sunnyCheckTrialOnly = previous })
	sunnyCheckTrialOnly = func(context.Context, string) sunnyTrialProbeResult {
		return sunnyTrialProbeResult{TrialError: "timeout"}
	}
	payload := map[string]any{"session_ids": []uint{session.ID}, "countries": []string{"JP"}, "offers": []string{sunnyFreeTeam}}
	task := s.createTask(sunnyTrialTaskType, "sunny", payload, 1)
	s.executeSunnyTrialTask(&task, payload)
	var account SunnyAccount
	if err := s.db.Where("email = ?", session.Email).First(&account).Error; err != nil {
		t.Fatal(err)
	}
	if account.TrialEligibility != sunnyTrialEligible || !strings.Contains(account.TrialCheckError, "timeout") || len(readTrialOffers(account.TrialCountryResultsJSON)) != 0 {
		t.Fatal("Team failure changed Plus eligibility or wrote an unconfirmed result")
	}
}

func TestTrialOfferNativeTeamAndOldWorker(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts":
			w.Write([]byte(`{"accounts":{"key":{"account":{"structure":"personal","account_id":"personal-id"}}}}`))
		case "/probe-trial":
			w.Write([]byte(`{"trial":{"state":"eligible","http":200}}`))
		default:
			if r.Header.Get("ChatGPT-Account-ID") != "personal-id" || r.URL.Query().Get("coupon") != sunnyFreeTeam {
				t.Error("missing account or team offer")
			}
			w.Write([]byte(`{"state":"eligible","coupon":"team-1-month-free"}`))
		}
	}))
	defer srv.Close()
	t.Setenv("PYTHON_WORKER_URL", srv.URL)
	orig, accounts := sunnyTrialCheckEndpoint, sunnyTrialAccountsEndpoint
	t.Cleanup(func() { sunnyTrialCheckEndpoint, sunnyTrialAccountsEndpoint = orig, accounts })
	sunnyTrialCheckEndpoint, sunnyTrialAccountsEndpoint = srv.URL, srv.URL+"/accounts"
	ctx := context.WithValue(context.Background(), sunnyTrialOfferKey{}, sunnyFreeTeam)
	if _, ok := probeSunnyTrialViaWorker(ctx, "token", ""); ok {
		t.Fatal("old Worker response applied to Team")
	}
	eligibility, _, _, _, err := probeSunnyTrial(ctx, srv.Client(), "token")
	if err != nil || eligibility != sunnyTrialEligible {
		t.Fatalf("%s %v", eligibility, err)
	}
}
