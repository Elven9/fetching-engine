package main

import (
	"fmt"
	"io"
	"runtime"
)

// Build information, set by the linker:
//
//	go build -ldflags "-X main.version=0.2.0 -X main.revision=$(git rev-parse HEAD)" ./cmd/server
var (
	version  = "dev"     // -X main.version=0.2.0 (no leading v)
	revision = "unknown" // -X main.revision=<full git SHA>
)

// isVersionFlag reports whether args ask for the version: exactly one argument, -version or
// --version. It is checked before ConfigFromArgs so that no other config is needed.
func isVersionFlag(args []string) bool {
	return len(args) == 1 && (args[0] == "-version" || args[0] == "--version")
}

// printVersion writes "fetch-engine <version> (<revision>, <go version>)" to w.
func printVersion(w io.Writer) {
	fmt.Fprintf(w, "fetch-engine %s (%s, %s)\n", version, revision, runtime.Version())
}
