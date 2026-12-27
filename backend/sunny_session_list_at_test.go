package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"
	"time"
)

func TestSunnySessionListFiltersAccessTokenStatus(t *testing.T) {
	s := newSunnySessionTestServer(t)
	group := SunnyMailboxGroup{Name: "AT filter group"}
	if err := s.db.Create(&group).Error; err != nil {
		t.Fatal(err)
	}
	statuses := []string{"valid", "valid", "invalid", "deactivated", "renewal_failed", "verification_required", "probe_failed", "probe_blocked", "blocked", "unknown", ""}
	ids := make([]uint, len(statuses))
	for i, status := range statuses {
		now := time.Now().Add(time.Duration(i) * time.Minute)
		mailbox := SunnyMailbox{Email: fmt.Sprintf("at-filter-%d@example.com", i), GroupID: group.ID, AccountType: "free", Enabled: true}
		if err := s.db.Create(&mailbox).Error; err != nil {
			t.Fatal(err)
		}
		account := SunnyAccount{MailboxID: mailbox.ID, Email: mailbox.Email, AccountType: "free", Status: "registered"}
		if err := s.db.Create(&account).Error; err != nil {
			t.Fatal(err)
		}
		session := SunnySession{AccountID: account.ID, Email: mailbox.Email, AccessToken: "test-token", AccessTokenStatus: status, AccessTokenCheckedAt: &now, CreatedAt: now, UpdatedAt: now}
		if err := s.db.Create(&session).Error; err != nil {
			t.Fatal(err)
		}
		ids[i] = session.ID
	}
	tests := []struct {
		name, query string
		want        []uint
	}{
		{"valid", "access_token_status=valid", ids[:2]},
		{"invalid", "access_token_status=invalid", ids[2:6]},
		{"normalized", "access_token_status=%20VALID%20", ids[:2]},
		{"combined plan", "access_token_status=valid&plan_type=free", ids[:2]},
		{"different plan", "access_token_status=valid&plan_type=plus", nil},
		{"combined search", "access_token_status=invalid&q=at-filter-2", ids[2:3]},
		{"combined group", fmt.Sprintf("access_token_status=valid&group_id=%d", group.ID), ids[:2]},
		{"different group", fmt.Sprintf("access_token_status=valid&group_id=%d", group.ID+1), nil},
		{"selection scope", fmt.Sprintf("access_token_status=invalid&selection_ids=%d,%d", ids[0], ids[2]), ids[2:3]},
		{"all states", "", append([]uint{1}, ids...)},
		{"unsupported filter", "access_token_status=unsupported", append([]uint{1}, ids...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Both paginated listing and select-all must use exactly the same
			// filter. A page size of one also verifies the unpaginated total.
			for _, selection := range []bool{false, true} {
				query := tt.query + "&page=1&page_size=1"
				if selection {
					query += "&selection=all"
				} else if tt.name == "selection scope" {
					continue
				}
				rec := httptest.NewRecorder()
				s.sunnySessions(rec, httptest.NewRequest(http.MethodGet, "/api/sunny/sessions?"+query, nil), nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
				var payload struct {
					Total int
					IDs   []uint
					Items []struct{ ID uint }
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
					t.Fatal(err)
				}
				if payload.Total != len(tt.want) {
					t.Fatalf("selection=%v total=%d want=%d", selection, payload.Total, len(tt.want))
				}
				if selection {
					sort.Slice(payload.IDs, func(i, j int) bool { return payload.IDs[i] < payload.IDs[j] })
					if len(payload.IDs) != len(tt.want) || (len(tt.want) > 0 && !reflect.DeepEqual(payload.IDs, tt.want)) {
						t.Fatalf("selected IDs=%v want=%v", payload.IDs, tt.want)
					}
				} else if len(payload.Items) != min(1, len(tt.want)) {
					t.Fatalf("page items=%v want count=%d", payload.Items, min(1, len(tt.want)))
				} else if len(payload.Items) > 0 {
					found := false
					for _, id := range tt.want {
						found = found || id == payload.Items[0].ID
					}
					if !found {
						t.Fatalf("page returned unmatched ID %d", payload.Items[0].ID)
					}
				}
			}
		})
	}
}
