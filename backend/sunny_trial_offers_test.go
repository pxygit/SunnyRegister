package main

import (
	"context"
	"encoding/json"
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
	if account.TrialEligibility != sunnyTrialEligible || !strings.Contains(account.TrialCheckError, "timeout") || readTrialOffers(account.TrialCountryResultsJSON)[sunnyFreeTeam]["JP"] != sunnyTrialUnknown {
		t.Fatal("Team failure changed Plus eligibility or was not recorded as unknown")
	}
}

func TestTrialRoundVerdictAndStoredChecks(t *testing.T) {
	const half = "plus-1-month-50-pct-off"
	for _, tc := range []struct {
		name, free, discount, team, status string
		unconfirmed                        int
	}{
		{"one hit", "eligible", "ineligible", "ineligible", "eligible", 0},
		{"team hit after timeout", "ineligible", "unknown", "eligible", "eligible", 1},
		{"hit before timeout", "eligible", "ineligible", "unknown", "eligible", 1},
		{"all negative", "ineligible", "ineligible", "ineligible", "ineligible", 0},
		{"partial", "ineligible", "unknown", "ineligible", "partial", 1},
		{"unavailable", "unknown", "unknown", "unknown", "failed", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSunnySessionTestServer(t)
			session := prepareSunnyTrialAccount(t, s)
			states := map[string]string{sunnyFreePlus: tc.free, half: tc.discount, sunnyFreeTeam: tc.team}
			previous := sunnyCheckTrialOnly
			t.Cleanup(func() { sunnyCheckTrialOnly = previous })
			sunnyCheckTrialOnly = func(ctx context.Context, _ string) sunnyTrialProbeResult {
				state := states[sunnyTrialOffer(ctx)]
				if state == sunnyTrialUnknown {
					return sunnyTrialProbeResult{TrialError: "timeout"}
				}
				return sunnyTrialProbeResult{Eligibility: state, TrialState: state, HTTP: 200}
			}
			payload := map[string]any{"session_ids": []uint{session.ID}, "countries": []string{"JP"}, "offers": []string{sunnyFreePlus, half, sunnyFreeTeam}}
			task := s.createTask(sunnyTrialTaskType, "sunny", payload, 1)
			s.executeSunnyTrialTask(&task, payload)
			result := jsonMap(task.ResultJSON)
			if intValue(result[tc.status], 0) != 1 || intValue(result["unconfirmed"], -1) != tc.unconfirmed || (task.ErrorCount == 1) != (tc.status == "failed") || task.SuccessCount+task.ErrorCount != 1 {
				t.Fatalf("result: %v", result)
			}
			if (task.Status == TaskFailed) != (tc.status == "failed") {
				t.Fatalf("incorrect terminal status: %s", task.Status)
			}
			var saved struct {
				Items []struct {
					Status string
					Checks []trialCheckRecord `json:"trial_checks"`
				}
			}
			if err := json.Unmarshal([]byte(task.ResultJSON), &saved); err != nil || len(saved.Items) != 1 || len(saved.Items[0].Checks) != 3 || saved.Items[0].Status != tc.status {
				t.Fatalf("missing checks: %v %v", err, saved)
			}
			var account SunnyAccount
			if err := s.db.Where("email = ?", session.Email).First(&account).Error; err != nil {
				t.Fatal(err)
			}
			history := readTrialOffers(account.TrialCountryResultsJSON)
			if history.matches("unknown", account.TrialEligibility, nil) || history.matches("unknown", "", []string{"JP"}) {
				t.Fatal("attempted probes must not be listed as never checked")
			}
			for _, c := range saved.Items[0].Checks {
				if c.Country != "JP" || c.Eligibility != states[c.Offer] || history[c.Offer][c.Country] != c.Eligibility || (c.TrialError == "timeout" && c.Retried) != (c.Eligibility == sunnyTrialUnknown) {
					t.Fatalf("invalid check: %+v, history: %v", c, history)
				}
			}
			if history.matches("none", account.TrialEligibility, nil) != (tc.status == sunnyTrialIneligible) || history.matches("none", "", []string{"JP"}) != (tc.status == sunnyTrialIneligible) {
				t.Fatalf("none filter: %v", history)
			}
		})
	}
}

func TestTrialEvidenceNativeAndWorker(t *testing.T) {
	for _, tc := range []struct{ body, worker, want string }{
		{`{"state":"not_eligible","eligible":true,"ineligibility_reason":"prior_offer"}`, `{"state":"not_eligible","ineligibility_reason":"prior_offer"}`, sunnyTrialIneligible},
		{`{"status":"redeemed","redemption":{"redeemed":true,"workspace_redeemed_at":"2026-01-01"}}`, `{"state":"redeemed","redeemed":true,"redeemed_at":"2026-01-01"}`, sunnyTrialIneligible},
		{`{"state":"eligible","redemption":{"redeemed":true}}`, `{"state":"eligible","redeemed":true}`, sunnyTrialIneligible},
		{`{"status":"pending"}`, `{"state":"pending"}`, sunnyTrialUnknown},
	} {
		t.Run(tc.worker, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/probe-trial" {
					trial := jsonMap(tc.worker)
					trial["http"] = 200
					writeJSON(w, 200, map[string]any{"trial": trial})
					return
				}
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			t.Setenv("PYTHON_WORKER_URL", srv.URL)
			orig := sunnyTrialCheckEndpoint
			t.Cleanup(func() { sunnyTrialCheckEndpoint = orig })
			sunnyTrialCheckEndpoint = srv.URL
			native := probeSunnyTrial(context.Background(), srv.Client(), "token")
			worker, ok := probeSunnyTrialViaWorker(context.Background(), "token", "")
			if !ok || native != worker || native.Eligibility != tc.want || (native.TrialError != "") != (tc.want == sunnyTrialUnknown) {
				t.Fatalf("native=%+v worker=%+v", native, worker)
			}
		})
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
	probe := probeSunnyTrial(ctx, srv.Client(), "token")
	if probe.TrialError != "" || probe.Eligibility != sunnyTrialEligible {
		t.Fatalf("Team: %+v", probe)
	}
}
