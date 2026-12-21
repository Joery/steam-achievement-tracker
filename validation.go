package main

import (
	"strings"
)

func validAppID(id string) bool {
	if len(id) == 0 || len(id) > 10 || id[0] == '0' {
		return false
	}
	var n uint64
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + uint64(c-'0')
	}
	return n <= 4294967295
}

func validSteamID(id string) bool {
	if len(id) != 17 {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return strings.HasPrefix(id, "7656")
}

func validHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
