package main

import (
	_ "embed"
	"fmt"
	"os"

	"github.com/ensamuel7/dex/mcp"
)

//go:embed LANGUAGE.md
var languageReference string

func runMCP() {
	exe, err := os.Executable()
	exitOn(err)
	dir, err := os.Getwd()
	exitOn(err)

	server := &mcp.Server{Exe: exe, Version: Version, Language: languageReference, Dir: dir}
	if err := server.Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
