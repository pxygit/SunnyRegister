package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	sunnyFreePlus = "plus-1-month-free"
	sunnyFreeTeam = "team-1-month-free"
)

var sunnyTrialOffers = map[string]string{
	sunnyFreePlus: "0元试用", "plus-1-month-50-pct-off": "1个月半价",
	"plus-2-months-50-pct-off": "2个月半价", "plus-3-months-50-pct-off": "3个月半价",
	sunnyFreeTeam: "Team 5席位",
}

func requestedTrialOffers(payload map[string]any) ([]string, error) {
	raw, present := payload["offers"]
	if !present { // Tasks created before multi-offer support.
		return []string{sunnyFreePlus}, nil
	}
	offers := []string{}
	for _, key := range stringSlice(raw) {
		if sunnyTrialOffers[key] == "" {
			return nil, fmt.Errorf("不支持的试用资格条目 %q", key)
		}
		if !slices.Contains(offers, key) {
			offers = append(offers, key)
		}
	}
	if len(offers) == 0 {
		return nil, fmt.Errorf("请至少选择一个试用资格条目")
	}
	return offers, nil
}

type sunnyTrialOfferKey struct{}

func sunnyTrialOffer(ctx context.Context) string {
	key, _ := ctx.Value(sunnyTrialOfferKey{}).(string)
	return fallback(key, sunnyFreePlus)
}

// Keep the original JSON column. Old flat country maps refer only to free Plus.
type trialOffers map[string]map[string]string

func (o trialOffers) put(key, country, state string) {
	// An inconclusive probe fills an empty slot, but never erases a confirmed answer.
	unconfirmed := state == sunnyTrialUnknown
	state = normalizeSunnyTrialEligibility(state)
	country, err := normalizeSunnyProxyCountry(strings.ToUpper(country))
	if err != nil || sunnyTrialOffers[key] == "" || (state == sunnyTrialUnknown && (!unconfirmed || o[key][country] != "")) {
		return
	}
	if o[key] == nil {
		o[key] = map[string]string{}
	}
	o[key][country] = state
}

func readTrialOffers(sources ...string) trialOffers {
	out := trialOffers{}
	for _, raw := range sources {
		if raw == "" || raw == "{}" {
			continue
		}
		var values map[string]any
		if json.Unmarshal([]byte(raw), &values) != nil {
			continue
		}
		for key, value := range values {
			switch v := value.(type) {
			case string:
				out.put(sunnyFreePlus, key, v)
			case map[string]any:
				for country, state := range v {
					out.put(key, country, text(state))
				}
			}
		}
	}
	return out
}

func sunnyTrialCountryResults(accountJSON, mailboxJSON string) map[string]string {
	return readTrialOffers(mailboxJSON, accountJSON)[sunnyFreePlus]
}

func (o trialOffers) merge(current trialOffers) {
	for key, results := range current {
		for country, state := range results {
			o.put(key, country, state)
		}
	}
}

func trialState(results map[string]string) string {
	state := sunnyTrialUnknown
	for _, v := range results {
		if v == sunnyTrialEligible {
			return sunnyTrialEligible
		}
		if v == sunnyTrialIneligible {
			state = v
		}
	}
	return state
}

func (o trialOffers) state(legacy string) string {
	result := trialState(o[sunnyFreePlus])
	if result == sunnyTrialUnknown {
		result = normalizeSunnyTrialEligibility(legacy)
	}
	if result == sunnyTrialEligible {
		return result
	}
	incomplete := false
	for _, countries := range o {
		for _, v := range countries {
			switch v {
			case sunnyTrialEligible:
				return sunnyTrialEligible
			case sunnyTrialIneligible:
				result = v
			case sunnyTrialUnknown:
				incomplete = true
			}
		}
	}
	if incomplete {
		if result == sunnyTrialIneligible {
			return "partial"
		}
		return "failed"
	}
	return result
}

// A selected offer must qualify in every requested country. With no specific
// offer, a country can be covered by any of the five offers.
func (o trialOffers) matches(filter, legacy string, countries []string) bool {
	switch filter {
	case "unknown":
		if len(countries) == 0 {
			return o.state(legacy) == sunnyTrialUnknown
		}
	case "none":
		if len(countries) == 0 {
			return o.state(legacy) == sunnyTrialIneligible
		}
	case "all":
		if len(countries) == 0 {
			return true
		}
	default:
		if sunnyTrialOffers[filter] == "" {
			return false
		}
		results := o[filter]
		if len(countries) == 0 {
			if filter == sunnyFreePlus && trialState(results) == sunnyTrialUnknown {
				return normalizeSunnyTrialEligibility(legacy) == sunnyTrialEligible
			}
			return trialState(results) == sunnyTrialEligible
		}
		for _, country := range countries {
			if results[country] != sunnyTrialEligible {
				return false
			}
		}
		return true
	}
	for _, country := range countries {
		checked, eligible, incomplete := false, false, false
		for _, results := range o {
			checked = checked || results[country] == sunnyTrialEligible || results[country] == sunnyTrialIneligible
			incomplete = incomplete || results[country] == sunnyTrialUnknown
			eligible = eligible || results[country] == sunnyTrialEligible
		}
		if (filter == "unknown" && (checked || incomplete)) || (filter == "none" && (!checked || eligible || incomplete)) || (filter == "all" && !eligible) {
			return false
		}
	}
	return true
}

// Checks retain evidence from this run even when the account has an older verdict.
type trialCheckRecord struct {
	Offer   string `json:"offer"`
	Country string `json:"country"`
	Retried bool   `json:"retried,omitempty"`
	sunnyTrialProbeResult
}

func trialCheckSummary(checks []trialCheckRecord) string {
	parts := make([]string, 0, len(checks))
	for _, check := range checks {
		label := sunnyTrialOffers[check.Offer]
		verdict := "未确认（" + check.TrialError + "）"
		switch check.Eligibility {
		case sunnyTrialEligible:
			verdict = "有资格"
		case sunnyTrialIneligible:
			verdict = "无资格"
			if check.Redeemed {
				verdict = "已兑换"
			} else if check.Reason != "" {
				verdict += "（" + check.Reason + "）"
			}
		}
		parts = append(parts, check.Country+" "+label+"："+verdict)
	}
	return strings.Join(parts, "；")
}

func (out sunnyTrialResult) verdict() string {
	state := out.Offers.state("")
	if state == sunnyTrialUnknown {
		return "failed"
	}
	return state
}

func probeTrialOffers(ctx context.Context, candidate sunnyTrialCandidate, groups map[string][]SunnyProxy, countries, offers []string) sunnyTrialResult {
	out := sunnyTrialResult{SessionID: candidate.SessionID, AccountID: candidate.AccountID, Email: candidate.Email, SkipReason: candidate.SkipReason, Error: candidate.Error, Offers: trialOffers{}}
	if out.SkipReason != "" || out.Error != "" {
		return out
	}
	meter := &sunnyTrafficMeter{}
	ctx = withSunnyTrafficMeter(ctx, meter)
	failures := []string{}
	for _, country := range countries {
		countryCtx := context.WithValue(ctx, sunnyTrialProxyContextKey{}, sunnyProxyURLFromCountryGroup(candidate.Email, groups[country]))
		for _, offer := range offers {
			if ctx.Err() != nil {
				return out
			}
			trial, retried := checkSunnyTrialWithRetry(context.WithValue(countryCtx, sunnyTrialOfferKey{}, offer), candidate.AccessToken)
			out.Retried = out.Retried || retried
			trial.Eligibility = normalizeSunnyTrialEligibility(trial.Eligibility)
			if trial.InvalidToken {
				out.InvalidToken = true
				trial.TrialError = fallback(trial.TrialError, "Access Token 无效或已过期")
			}
			if trial.TrialError != "" || trial.Eligibility == sunnyTrialUnknown {
				trial.Eligibility = sunnyTrialUnknown
				trial.TrialError = fallback(trial.TrialError, "无法确认资格")
				failures = append(failures, country+" / "+offer+"："+trial.TrialError)
			}
			out.Offers.put(offer, country, trial.Eligibility)
			out.Checks = append(out.Checks, trialCheckRecord{Offer: offer, Country: country, Retried: retried, sunnyTrialProbeResult: trial})
			if trial.InvalidToken {
				break
			}
		}
		if out.InvalidToken {
			break
		}
	}
	out.TrialError = strings.Join(failures, "；")
	out.TrafficBytes = meter.totalBytes()
	return out
}
