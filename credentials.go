package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const configSchema = 2
const secretKeySize = 32
const credentialNotice = "Steam API key unavailable. Enter your API key in Settings to restore sync."

type diskConfig struct {
	Config
	LegacyAPIKey string `json:"steam_api_key,omitempty"`
}

func readSecretKey(dir string) ([]byte, error) {
	path := filepath.Join(dir, "secret.key")
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(key) != secretKeySize {
		return nil, errors.New("Invalid secret.key length")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm() != 0600 {
		if err := os.Chmod(path, 0600); err != nil {
			return nil, fmt.Errorf("Restrict secret.key permissions: %w", err)
		}
	}
	return key, nil
}

func ensureSecretKey(dir string, allowNew bool) ([]byte, error) {
	key, err := readSecretKey(dir)
	if err == nil {
		return key, nil
	}
	if !allowNew {
		return nil, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		old, readErr := os.ReadFile(filepath.Join(dir, "secret.key"))
		if readErr != nil || len(old) == secretKeySize {
			return nil, err
		}
	}
	key = make([]byte, secretKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := atomicWrite(filepath.Join(dir, "secret.key"), key); err != nil {
		return nil, err
	}
	return key, nil
}

func keyAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != secretKeySize {
		return nil, errors.New("Invalid encryption key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func encryptAPIKey(key []byte, apiKey string) (string, error) {
	aead, err := keyAEAD(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(apiKey), []byte("SAT steam_api_key v1"))
	return "v1:" + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func decryptAPIKey(key []byte, encoded string) (string, error) {
	aead, err := keyAEAD(key)
	if err != nil {
		return "", err
	}
	if len(encoded) < 3 || encoded[:3] != "v1:" {
		return "", errors.New("Unsupported encrypted API key format")
	}
	sealed, err := base64.RawStdEncoding.DecodeString(encoded[3:])
	if err != nil || len(sealed) < aead.NonceSize()+aead.Overhead() {
		return "", errors.New("Invalid encrypted API key")
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte("SAT steam_api_key v1"))
	if err != nil || !validHex(string(plain), 32) {
		return "", errors.New("Could not decrypt Steam API key")
	}
	return string(plain), nil
}

func loadConfig(dir string) (Config, bool, error) {
	var disk diskConfig
	if err := readJSON(filepath.Join(dir, "config.json"), &disk); err != nil {
		return Config{}, false, err
	}
	c := disk.Config
	if c.Version != 1 && c.Version != configSchema {
		return Config{}, false, errors.New("Unsupported config.json schema")
	}
	if !validSteamID(c.SteamID) || !validHex(c.PasswordHash, 64) || !validHex(c.PasswordSalt, 64) {
		return Config{}, false, errors.New("Invalid SAT configuration")
	}
	if err := os.Chmod(filepath.Join(dir, "config.json"), 0600); err != nil {
		return Config{}, false, err
	}
	if c.Version == 1 {
		if !validHex(disk.LegacyAPIKey, 32) {
			return Config{}, false, errors.New("Invalid legacy Steam API key")
		}
		c.APIKey = disk.LegacyAPIKey
		return c, true, nil
	}
	if c.EncryptedAPIKey != "" {
		if key, err := readSecretKey(dir); err == nil {
			c.APIKey, _ = decryptAPIKey(key, c.EncryptedAPIKey)
		}
	}
	return c, false, nil
}

func saveConfig(dir string, c *Config, allowNewKey bool) error {
	if !validHex(c.APIKey, 32) {
		return errors.New("A valid Steam API key is required")
	}
	key, err := ensureSecretKey(dir, allowNewKey)
	if err != nil {
		return err
	}
	encoded := c.EncryptedAPIKey
	if old, err := decryptAPIKey(key, encoded); err != nil || old != c.APIKey {
		encoded, err = encryptAPIKey(key, c.APIKey)
		if err != nil {
			return err
		}
	}
	copy := *c
	copy.Version = configSchema
	copy.EncryptedAPIKey = encoded
	if err := writeJSON(filepath.Join(dir, "config.json"), copy, false); err != nil {
		return err
	}
	*c = copy
	return nil
}
