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

	for _, dep := range info.Deps {
		if dep.Path == "github.com/xavier34s/QuarryDB/v2" {
			quarrydbVersion = dep.Version
			if dep.Replace != nil {
				if dep.Replace.Version != "" {
					quarrydbVersion = dep.Replace.Version
				} else {
					quarrydbVersion = "(devel)"
				}
			}
