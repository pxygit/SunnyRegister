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

var sunnyTrialOffers = []string{sunnyFreePlus, "plus-1-month-50-pct-off", "plus-2-months-50-pct-off", "plus-3-months-50-pct-off", sunnyFreeTeam}

func requestedTrialOffers(payload map[string]any) ([]string, error) {
	raw, present := payload["offers"]
	if !present { // Tasks created before multi-offer support.
		return []string{sunnyFreePlus}, nil
	}
	offers := []string{}
	for _, key := range stringSlice(raw) {
		if !slices.Contains(sunnyTrialOffers, key) {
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
	state = normalizeSunnyTrialEligibility(state)
	country, err := normalizeSunnyProxyCountry(strings.ToUpper(country))
	if err != nil || state == sunnyTrialUnknown || !slices.Contains(sunnyTrialOffers, key) {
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
	if len(results) == 0 {
		return sunnyTrialUnknown
	}
	for _, state := range results {
		if state == sunnyTrialEligible {
			return sunnyTrialEligible
		}
	}
	return sunnyTrialIneligible
}

func (o trialOffers) state(legacy string) string {
	result := normalizeSunnyTrialEligibility(legacy)
	if len(o[sunnyFreePlus]) > 0 {
		result = trialState(o[sunnyFreePlus])
	}
	for _, countries := range o {
		if trialState(countries) == sunnyTrialEligible {
			return sunnyTrialEligible
		}
		if len(countries) > 0 && result == sunnyTrialUnknown {
			result = sunnyTrialIneligible
		}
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
		if !slices.Contains(sunnyTrialOffers, filter) {
			return false
		}
		results := o[filter]
		if len(countries) == 0 {
			if filter == sunnyFreePlus && len(results) == 0 {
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
		checked, eligible := false, false
		for _, results := range o {
			checked = checked || results[country] != ""
			eligible = eligible || results[country] == sunnyTrialEligible
		}
		if (filter == "unknown" && checked) || (filter == "none" && (!checked || eligible)) || (filter == "all" && !eligible) {
			return false
		}
	}
	return true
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
			if trial.InvalidToken {
				out.InvalidToken = true
				out.TrialError = fallback(trial.TrialError, "Access Token 无效或已过期")
				break
			}
			if normalizeSunnyTrialEligibility(trial.Eligibility) == sunnyTrialUnknown {
				failures = append(failures, country+" / "+offer+"："+fallback(trial.TrialError, "无法确认资格"))
				continue
			}
			out.Offers.put(offer, country, trial.Eligibility)
		}
		if out.InvalidToken {
			break
		}
	}
	if !out.InvalidToken {
		out.TrialError = strings.Join(failures, "；")
	}
	out.TrafficBytes = meter.totalBytes()
	return out
}
