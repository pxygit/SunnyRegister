package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestSunnyProxyImportDeduplicatesAddressesWithinRequest(t *testing.T) {
	for _, count := range []int{10, 20} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			s := newSunnySessionTestServer(t)
			addresses := make([]string, count)
			for i := range addresses {
				addresses[i] = fmt.Sprintf("http://proxy-%d.example:8080", i)
			}
			// Older clients sent the first entry in both address and addresses.
			payload := map[string]any{
				"addresses": addresses,
				"address":   addresses[0],
				"country":   "JP",
				"status":    "disabled",
				"enabled":   false,
			}
			if count == 20 {
				payload["addresses"] = append(addresses, addresses[count-1])
				payload["lines"] = "  proxy-0.example:8080\r\n" + addresses[1]
			}
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/sunny/proxy-config/pool", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			s.sunnyProxyPool(rec, req, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("import status = %d, body = %s", rec.Code, rec.Body)
			}
			var result struct{ Created int }
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Created != count {
				t.Errorf("reported %d imports, want %d", result.Created, count)
			}
			var stored []string
			if err := s.db.Model(&SunnyProxy{}).Order("id asc").Pluck("address", &stored).Error; err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored, addresses) {
				t.Fatalf("stored addresses = %v, want %v", stored, addresses)
			}
		})
	}
}
