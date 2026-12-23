package main

import "gorm.io/gorm"

// Legacy accounts have no reliable historical browser identity. Keep one fixed profile.
const sunnyLegacyBrowserFingerprintJSON = `{"user_agent":"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36","locale":"ja-JP","languages":["ja-JP","ja"],"timezone":"Asia/Tokyo","viewport_width":1365,"viewport_height":768,"screen_width":1366,"screen_height":768,"outer_width":1381,"outer_height":848,"device_scale_factor":1,"hardware_concurrency":8,"device_memory":8,"platform":"Win32"}`

func migrateSunnyBrowserFingerprints(tx *gorm.DB) error {
	if err := tx.Exec(sunnyBrowserFingerprintSchema).Error; err != nil {
		return err
	}
	return tx.Exec(`UPDATE sunny_identities SET browser_fingerprint_json = ?
        WHERE coalesce(browser_fingerprint_json,'') IN ('','{}')
        AND (account_id IS NOT NULL OR session_id IS NOT NULL OR registered_at IS NOT NULL
            OR coalesce(access_token,'') <> '' OR coalesce(openai_rt,'') <> ''
            OR status IN ('已注册','registered','已接码','phone_bound','已反代','reverse_proxied','登录刷新'))`, sunnyLegacyBrowserFingerprintJSON).Error
}
