package main

const defaultSyncInterval = 8

type Config struct {
	Version         int    `json:"schema_version"`
	SteamID         string `json:"steam_id"`
	SteamName       string `json:"steam_name"`
	APIKey          string `json:"-"`
	EncryptedAPIKey string `json:"steam_api_key_encrypted,omitempty"`
	PasswordSalt    string `json:"password_salt"`
	PasswordHash    string `json:"password_hash"`
	TimeZone        string `json:"time_zone"`
	SyncInterval    *int   `json:"sync_interval_hours,omitempty"`
}

func validSyncInterval(hours int) bool {
	switch hours {
	case 0, 1, 2, 4, 8, 12, 24, 48:
		return true
	}
	return false
}

func (c Config) intervalHours() int {
	if c.SyncInterval == nil || !validSyncInterval(*c.SyncInterval) {
		return defaultSyncInterval
	}
	return *c.SyncInterval
}
