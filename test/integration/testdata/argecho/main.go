package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
)

var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		if hold := os.Getenv("PS1_HOLD"); hold != "" {
			exe, _ := os.Executable()
			res, err := http.Get(hold + "?path=" + url.QueryEscape(exe))
			if err != nil || res.StatusCode != http.StatusOK {
				fmt.Fprintln(os.Stderr, "not held:", err)
				os.Exit(1)
			}
		}
		fmt.Println("slicc " + version)
		return
	}
	cwd, _ := os.Getwd()
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": os.Args[1:], "cwd": cwd})
}
