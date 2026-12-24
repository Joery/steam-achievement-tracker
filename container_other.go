//go:build !linux

package main

import "errors"

func startContainer(_ []string) error {
	return errors.New("The Docker entrypoint requires Linux")
}
