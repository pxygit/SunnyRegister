package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSunnyBrowserFingerprintMigrationKeepsRecordedProfiles(t *testing.T) {
	db := newSunnyIdentityTestDB(t)
	if err := migrateSunnyDatabase(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO sunny_identities(email,mailbox_id,account_id,status,access_token) VALUES ('legacy-fp@example.org',nextval('sunny_identity_mailbox_seq'),nextval('sunny_identity_account_seq'),'已注册','keep-at')").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO sunny_mailboxes(email,status) VALUES ('new-fp@example.org','未注册'),('saved-fp@example.org','已注册')").Error; err != nil {
		t.Fatal(err)
	}
	custom := strings.ReplaceAll(sunnyLegacyBrowserFingerprintJSON, "152.0.0.0", "146.0.0.0")
	if err := db.Exec("UPDATE sunny_identities SET browser_fingerprint_json=? WHERE email='saved-fp@example.org'", custom).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := migrateSunnyDatabase(db); err != nil {
			t.Fatal(err)
		}
	}
	var rows []struct{ Email, BrowserFingerprintJSON, AccessToken string }
	if err := db.Table("sunny_identities").Select("email,browser_fingerprint_json,access_token").Order("email").Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].BrowserFingerprintJSON != sunnyLegacyBrowserFingerprintJSON || rows[0].AccessToken != "keep-at" || rows[1].BrowserFingerprintJSON != "" || rows[2].BrowserFingerprintJSON != custom {
		t.Fatalf("wrong migration result: %+v", rows)
	}
	// A partial GORM save must never overwrite a worker-owned profile.
	var mailbox SunnyMailbox
	if err := db.Select("id,email").Where("email=?", "saved-fp@example.org").First(&mailbox).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&mailbox).Error; err != nil {
		t.Fatal(err)
	}
	var saved SunnyMailbox
	if err := db.First(&saved, mailbox.ID).Error; err != nil || saved.BrowserFingerprintJSON != custom {
		t.Fatalf("profile changed after partial save: %q %v", saved.BrowserFingerprintJSON, err)
	}
}

func TestSunnySessionListIncludesSavedBrowserFingerprint(t *testing.T) {
	var expected map[string]any
	if err := json.Unmarshal([]byte(sunnyLegacyBrowserFingerprintJSON), &expected); err != nil {
		t.Fatal(err)
	}
	row := serializeSunnySessionList(sunnySessionListRow{BrowserFingerprintJSON: sunnyLegacyBrowserFingerprintJSON}, nil)
	if dumpJSON(row["browser_fingerprint"]) != dumpJSON(expected) {
		t.Fatalf("missing profile: %#v", row["browser_fingerprint"])
	}
}
