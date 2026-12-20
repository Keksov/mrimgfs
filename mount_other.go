//go:build !linux

package main

import "fmt"

func cmdMount(args []string) error {
	return fmt.Errorf("mount works only on Linux; use extract and mount the raw image")
}
