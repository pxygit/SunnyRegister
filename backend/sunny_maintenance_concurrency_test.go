package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSunnyMaintenanceConcurrencySettingsAreIndependent(t *testing.T) {
	s := newSunnySessionTestServer(t)
	config := mergeConfig(defaultSunnyMaintenanceConfigForCPU(4), map[string]any{
		"batch_health_concurrency": 2, "renewal_concurrency": 3,
		"trial_concurrency": 4, "payment_probe_concurrency": 5, "subscription_concurrency": 6,
		"add_ls_concurrency": 7, "rebind_concurrency": 8, "sub2_import_concurrency": 9,
		"payment_country_concurrency": 10, "health_concurrency": 11, "at_concurrency": 13,
	})
	body, _ := json.Marshal(config)
	rec := httptest.NewRecorder()
	s.sunnyMaintenanceConfigHandler(rec, httptest.NewRequest(http.MethodPut, "/sunny/maintenance-config", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	checks := []struct {
		name      string
		got, want int
	}{
		{"batch health", s.sunnyBatchHealthCheckConcurrency(), 2},
		{"renewal precheck", s.sunnyAccessTokenCheckConcurrency(false), 2},
		{"renewal", s.sunnyATConcurrency(), 3},
		{"trial", s.sunnyTrialConcurrency(), 4},
		{"payment", s.sunnyPaymentProbeConcurrency(), 5},
		{"subscription", s.sunnySubscriptionConcurrency(), 6},
		{"add LS", s.sunnyAddLSConcurrency(), 7},
		{"rebind", s.sunnyRebindConcurrency(), 8},
		{"reverse proxy", s.sunnySub2ImportConcurrency(), 9},
		{"payment countries", s.sunnyPaymentCountryConcurrency(), 10},
		{"scheduled health", s.sunnyHealthCheckConcurrency(), 11},
		{"scheduled AT", s.sunnyAccessTokenCheckConcurrency(true), 13},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Errorf("%s = %d, want %d", check.name, check.got, check.want)
		}
	}
	loaded := s.loadSunnyMaintenanceConfig()
	rec = httptest.NewRecorder()
	s.sunnyMaintenanceConfigHandler(rec, httptest.NewRequest(http.MethodGet, "/sunny/maintenance-config", nil))
	var returned map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &returned); err != nil {
		t.Fatal(err)
	}
	for _, spec := range sunnyConcurrencyConfigSpecs {
		want := intValue(config[spec.Key], 0)
		if intValue(loaded[spec.Key], 0) != want || intValue(returned[spec.Key], 0) != want {
			t.Errorf("%s did not survive save/load: loaded=%v returned=%v want=%d", spec.Key, loaded[spec.Key], returned[spec.Key], want)
		}
	}
	for _, key := range []string{"batch_health_concurrency", "renewal_concurrency"} {
		for _, value := range []int{0, -1} {
			invalid := mergeConfig(config, map[string]any{key: value})
			if _, err := normalizeSunnyMaintenanceConfig(invalid); err == nil {
				t.Errorf("accepted %s=%d", key, value)
			}
		}
	}
}

func TestSunnyMaintenanceConcurrencyMigratesSharedLimits(t *testing.T) {
	s := newSunnySessionTestServer(t)
	s.sunnySaveConfig(sunnyCfgMaintenance, map[string]any{"health_concurrency": 7, "at_concurrency": 5})
	check := func(config map[string]any) {
		t.Helper()
		for key, want := range map[string]int{"batch_health_concurrency": 7, "health_concurrency": 7, "renewal_concurrency": 5, "at_concurrency": 5} {
			if intValue(config[key], 0) != want {
				t.Errorf("%s = %v, want %d", key, config[key], want)
			}
		}
	}
	check(s.loadSunnyMaintenanceConfig())
	rec := httptest.NewRecorder()
	s.sunnyMaintenanceConfigHandler(rec, httptest.NewRequest(http.MethodGet, "/sunny/maintenance-config", nil))
	var config map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &config); err != nil {
		t.Fatal(err)
	}
	check(config)
}

func TestSunnyRenewalTaskCapturesSeparatePhaseLimits(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprint(automatic), func(t *testing.T) {
			s := newSunnySessionTestServer(t)
			s.maintenance = map[string]any{"batch_health_concurrency": 7, "renewal_concurrency": 2, "health_concurrency": 19, "at_concurrency": 23}
			var session SunnySession
			if err := s.db.First(&session).Error; err != nil {
				t.Fatal(err)
			}
			var task Task
			if automatic {
				source := s.createTask(sunnyAccessTokenCheckTaskType, "sunny", map[string]any{}, 1)
				task = s.createSunnyAccessTokenRenewalTask(&source, "access_token_check", []uint{session.AccountID})
			} else {
				rec := httptest.NewRecorder()
				body := fmt.Sprintf(`{"session_ids":[%d],"concurrency":99,"probe_concurrency":99}`, session.ID)
				s.sunnyTasks(rec, httptest.NewRequest(http.MethodPost, "/api/sunny/tasks/refresh-session", strings.NewReader(body)), []string{"refresh-session"})
				if rec.Code != http.StatusOK {
					t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
				}
				if err := s.db.Where("type = ?", "sunny_refresh_session").First(&task).Error; err != nil {
					t.Fatal(err)
				}
			}
			payload := jsonMap(task.PayloadJSON)
			if intValue(payload["probe_concurrency"], 0) != 7 || intValue(payload["concurrency"], 0) != 2 {
				t.Fatalf("incorrect phase limits: probe=%v renewal=%v", payload["probe_concurrency"], payload["concurrency"])
			}
		})
	}
}

func TestSunnyHealthAndATWorkerPoolsUseTheirOwnLimits(t *testing.T) {
	for _, test := range []struct {
		name          string
		scheduled, at bool
		want          int
	}{
		{"batch health", false, false, 2}, {"scheduled health", true, false, 3},
		{"renewal precheck", false, true, 2}, {"scheduled AT", true, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newSunnySessionTestServer(t)
			s.maintenance = map[string]any{"batch_health_concurrency": 2, "health_concurrency": 3, "at_concurrency": 1, "renewal_concurrency": 4}
			for i := 0; i < 3; i++ {
				account := SunnyAccount{Email: fmt.Sprintf("pool-%d@example.com", i), Status: "registered", AccessToken: "test-at"}
				if err := s.db.Create(&account).Error; err != nil {
					t.Fatal(err)
				}
				session := SunnySession{AccountID: account.ID, Email: account.Email, AccessToken: "test-at", HealthCheckStatus: "alive"}
				if err := s.db.Create(&session).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := s.db.Model(&SunnySession{}).Where("1=1").Update("health_check_status", "alive").Error; err != nil {
				t.Fatal(err)
			}
			var ids []uint
			s.db.Model(&SunnySession{}).Pluck("id", &ids)
			started := make(chan struct{}, len(ids))
			release := make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			var active, peak atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				current := active.Add(1)
				defer active.Add(-1)
				for old := peak.Load(); current > old; old = peak.Load() {
					if peak.CompareAndSwap(old, current) {
						break
					}
				}
				started <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"five_hours":{"used":0,"limit":10}}`))
			}))
			oldEndpoint := sunnyProbeAccessTokenEndpoint
			sunnyProbeAccessTokenEndpoint = upstream.URL
			defer func() { sunnyProbeAccessTokenEndpoint = oldEndpoint }()
			defer upstream.Close()
			defer unblock()
			payload := map[string]any{"session_ids": ids, "scheduled": test.scheduled}
			var task Task
			var err error
			if test.at {
				task, err = s.createSunnyAccessTokenCheckTask(payload)
			} else {
				task, err = s.createSunnyHealthTask(payload)
			}
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				if test.at {
					s.executeSunnyAccessTokenCheckTask(&task, payload)
				} else {
					s.executeSunnyAccountHealthCheckTask(&task, payload)
				}
			}()
			for i := 0; i < test.want; i++ {
				select {
				case <-started:
				case <-time.After(3 * time.Second):
					unblock()
					<-done
					t.Fatalf("only reached %d concurrent probes, want %d", i, test.want)
				}
			}
			// Every worker is held upstream, so an extra request proves the wrong pool
			// size was selected rather than merely a scheduling timing difference.
			select {
			case <-started:
				unblock()
				<-done
				t.Fatalf("pool exceeded limit %d", test.want)
			case <-time.After(20 * time.Millisecond):
			}
			unblock()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("worker pool did not finish")
			}
			if peak.Load() != int32(test.want) || task.Status != TaskSucceeded || task.SuccessCount != len(ids) {
				t.Fatalf("peak=%d want=%d task=%s successes=%d", peak.Load(), test.want, task.Status, task.SuccessCount)
			}
		})
	}
}
