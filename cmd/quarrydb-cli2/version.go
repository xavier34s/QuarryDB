package main

import (
	"fmt"
	"runtime/debug"
)

func printVersion() {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		fmt.Println("quarrydb version: unknown")
		fmt.Println("quarrydb-cli version: unknown")
		return
	}

	cliVersion := info.Main.Version
	quarrydbVersion := "unknown"

