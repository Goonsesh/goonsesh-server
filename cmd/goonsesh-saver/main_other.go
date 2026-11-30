//go:build !windows

package main

import (
	"fmt"
	"os"
)

// The screen saver is a Windows program; elsewhere it only says so (keeps go build ./... green).
func main() {
	fmt.Fprintln(os.Stderr, "goonsesh-saver is a Windows screen saver; build it with GOOS=windows.")
	os.Exit(1)
}
