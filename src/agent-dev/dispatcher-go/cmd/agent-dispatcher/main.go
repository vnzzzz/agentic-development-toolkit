package main

import (
	"fmt"
	"os"
	"syscall"
)

var version = "dev"

func main() {
	syscall.Umask(0077)
	if err := cli(os.Args[1:]); err != nil {
		// Do not echo remote data or command output.
		fmt.Fprintln(os.Stderr, "DISPATCHER_HALTED:", err)
		os.Exit(1)
	}
}
